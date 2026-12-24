package mdb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/net/proxy"
)

type contextDialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// proxyDialer connects through a SOCKS5 or an HTTP proxy.
func proxyDialer(address string) (contextDialer, error) {
	if !strings.Contains(address, "://") {
		address = "socks5://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return nil, errors.New("The proxy address is not valid. Use socks5://host:port or http://host:port")
	}
	switch {
	case u.User != nil:
		return nil, errors.New("The proxy address must not have a login, because the app would save it in a file")
	case u.Scheme == "socks5" || u.Scheme == "socks5h":
		d, err := proxy.SOCKS5("tcp", u.Host, nil, &net.Dialer{})
		if err != nil {
			return nil, err
		}
		return d.(contextDialer), nil
	case u.Scheme == "http":
		return httpProxy(u.Host), nil
	}
	return nil, errors.New("The proxy address must start with socks5:// or http://")
}

type httpProxy string

func (h httpProxy) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, string(h))
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", address, address)
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, nil)
	if err == nil && res.StatusCode != http.StatusOK {
		err = fmt.Errorf("the proxy answered: %s", res.Status)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return bufferedConn{conn, r}, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// tunnel is an SSH connection. It opens on the first use, and again after a loss.
type tunnel struct {
	host, keyFile string
	config        ssh.ClientConfig
	base          contextDialer

	mu     sync.Mutex
	client *ssh.Client
}

// newTunnel reads user@host:port.
func newTunnel(address, keyFile string, base contextDialer) (*tunnel, error) {
	user, host, ok := strings.Cut(address, "@")
	if !ok || user == "" || host == "" || strings.ContainsAny(host, "@/ ") || strings.Contains(user, ":") {
		return nil, errors.New("The SSH address must be user@host or user@host:port, without a password")
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(strings.Trim(host, "[]"), "22")
	}
	return &tunnel{host: host, keyFile: keyFile, base: base, config: ssh.ClientConfig{User: user, Timeout: connectLimit}}, nil
}

func (t *tunnel) open(ctx context.Context) (*ssh.Client, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	config := t.config
	check, err := knownhosts.New(filepath.Join(home, ".ssh", "known_hosts"))
	if err != nil {
		return nil, fmt.Errorf("SSH needs the file known_hosts. Connect one time with ssh first: %w", err)
	}
	config.HostKeyCallback = check
	config.HostKeyAlgorithms = knownAlgorithms(check, t.host)
	if len(config.HostKeyAlgorithms) == 0 {
		return nil, fmt.Errorf("The SSH host %s is not in known_hosts. Connect one time with ssh first", t.host)
	}
	signers, closeAgent, err := keys(home, t.keyFile)
	if err != nil {
		return nil, err
	}
	defer closeAgent()
	config.Auth = []ssh.AuthMethod{ssh.PublicKeys(signers...)}
	conn, err := t.base.DialContext(ctx, "tcp", t.host)
	if err != nil {
		return nil, fmt.Errorf("SSH: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	c, channels, requests, err := ssh.NewClientConn(conn, t.host, &config)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("SSH: %w", err)
	}
	return ssh.NewClient(c, channels, requests), nil
}

// knownAlgorithms returns the key types that known_hosts has for the host.
// Without them, the server can offer a type that the file does not have.
func knownAlgorithms(check ssh.HostKeyCallback, host string) []string {
	var unknown *knownhosts.KeyError
	if err := check(host, &net.TCPAddr{IP: net.IPv4zero}, noKey{}); !errors.As(err, &unknown) {
		return nil
	}
	var out []string
	for _, k := range unknown.Want {
		if t := k.Key.Type(); t == ssh.KeyAlgoRSA {
			out = append(out, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		} else {
			out = append(out, t)
		}
	}
	return out
}

type noKey struct{}

func (noKey) Type() string                        { return "none" }
func (noKey) Marshal() []byte                     { return []byte("none") }
func (noKey) Verify([]byte, *ssh.Signature) error { return errors.New("no key") }

// keys returns the key of the file. Without a file, it returns the keys of the
// agent and the usual files.
func keys(home, file string) ([]ssh.Signer, func(), error) {
	read := func(path string) (ssh.Signer, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return ssh.ParsePrivateKey(data)
	}
	if file != "" {
		if rest, ok := strings.CutPrefix(filepath.ToSlash(file), "~/"); ok {
			file = filepath.Join(home, rest)
		}
		s, err := read(file)
		var locked *ssh.PassphraseMissingError
		if errors.As(err, &locked) {
			err = errors.New("the key has a passphrase. Add it to the SSH agent, and leave the key field empty")
		}
		if err != nil {
			return nil, nil, fmt.Errorf("SSH key: %w", err)
		}
		return []ssh.Signer{s}, func() {}, nil
	}
	var out []ssh.Signer
	done := func() {}
	if conn, err := agentConn(); err == nil {
		if out, err = agent.NewClient(conn).Signers(); err != nil {
			conn.Close()
		} else {
			done = func() { conn.Close() }
		}
	}
	for _, name := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
		if s, err := read(filepath.Join(home, ".ssh", name)); err == nil {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, nil, errors.New("SSH: there is no key. Give the file of a key, or start the SSH agent")
	}
	return out, done, nil
}

func agentConn() (io.ReadWriteCloser, error) {
	if socket := os.Getenv("SSH_AUTH_SOCK"); socket != "" {
		return net.Dial("unix", socket)
	}
	if runtime.GOOS == "windows" {
		return os.OpenFile(`\\.\pipe\openssh-ssh-agent`, os.O_RDWR, 0)
	}
	return nil, errors.New("no agent")
}

func (t *tunnel) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for try := 0; ; try++ {
		fresh := t.client == nil
		if fresh {
			c, err := t.open(ctx)
			if err != nil {
				return nil, err
			}
			t.client = c
		}
		conn, err := t.client.DialContext(ctx, network, address)
		var refused *ssh.OpenChannelError
		if err == nil || fresh || try > 0 || errors.As(err, &refused) || ctx.Err() != nil {
			return conn, err
		}
		t.client.Close() // the connection is lost
		t.client = nil
	}
}

func (t *tunnel) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.client != nil {
		t.client.Close()
		t.client = nil
	}
}
