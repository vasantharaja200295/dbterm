package mdb

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// serve runs handle for each connection, and returns the address.
func serve(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	return l.Addr().String()
}

func echo(t *testing.T) string {
	return serve(t, func(c net.Conn) { io.Copy(c, c); c.Close() })
}

// talks sends a text through the connection and reads it back.
func talks(t *testing.T, d contextDialer, address string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "hello")
	got := make([]byte, 5)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "hello" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestProxy(t *testing.T) {
	target := echo(t)
	used := 0
	address := serve(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		req, err := http.ReadRequest(r)
		if err != nil || req.Method != http.MethodConnect {
			c.Close()
			return
		}
		used++
		if req.Host != target {
			io.WriteString(c, "HTTP/1.1 403 Forbidden\r\n\r\n")
			c.Close()
			return
		}
		to, _ := net.Dial("tcp", target)
		io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		go io.Copy(to, r)
		io.Copy(c, to)
	})
	d, err := proxyDialer("http://" + address)
	if err != nil {
		t.Fatal(err)
	}
	talks(t, d, target)
	if used != 1 {
		t.Error("the proxy is not used")
	}
	if _, err := d.DialContext(t.Context(), "tcp", "other.example:1"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Error(err)
	}
	for _, bad := range []string{"http://user:pw@h:1", "ftp://h:1", "://"} {
		if _, err := proxyDialer(bad); err == nil {
			t.Errorf("%s is accepted", bad)
		}
	}
	if _, err := proxyDialer("localhost:1080"); err != nil {
		t.Error(err)
	}
}

func signer(t *testing.T) (ssh.Signer, []byte) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	return s, pem.EncodeToMemory(block)
}

func TestTunnel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	host, _ := signer(t)
	user, private := signer(t)
	config := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if c.User() == "me" && string(k.Marshal()) == string(user.PublicKey().Marshal()) {
			return nil, nil
		}
		return nil, io.EOF
	}}
	config.AddHostKey(host)
	conns := make(chan *ssh.ServerConn, 10)
	address := serve(t, func(c net.Conn) {
		server, channels, requests, err := ssh.NewServerConn(c, config)
		if err != nil {
			return
		}
		conns <- server
		go ssh.DiscardRequests(requests)
		for n := range channels {
			var to struct {
				Host       string
				Port       uint32
				Origin     string
				OriginPort uint32
			}
			ssh.Unmarshal(n.ExtraData(), &to)
			ch, reqs, err := n.Accept()
			if err != nil {
				return
			}
			go ssh.DiscardRequests(reqs)
			go func() { io.Copy(ch, ch); ch.Close() }()
		}
	})
	key := filepath.Join(home, "key")
	os.WriteFile(key, private, 0o600)
	open := func(address, key string) *tunnel {
		t.Helper()
		d, err := newTunnel(address, key, &net.Dialer{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Close)
		return d
	}
	refused := func(d *tunnel, want string) {
		t.Helper()
		if _, err := d.DialContext(t.Context(), "tcp", "db:27017"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	refused(open("me@"+address, key), "known_hosts")
	known := filepath.Join(home, ".ssh", "known_hosts")
	os.MkdirAll(filepath.Dir(known), 0o700)
	os.WriteFile(known, []byte("other.example "+strings.SplitN(knownhosts.Line([]string{"x"}, host.PublicKey()), " ", 2)[1]+"\n"), 0o600)
	refused(open("me@"+address, key), "is not in known_hosts")

	os.WriteFile(known, []byte(knownhosts.Line([]string{address}, host.PublicKey())+"\n"), 0o600)
	d := open("me@"+address, key)
	talks(t, d, "db:27017")
	talks(t, d, "db:27017")
	(<-conns).Close() // the tunnel opens again
	time.Sleep(100 * time.Millisecond)
	talks(t, d, "db:27017")
	refused(open("eve@"+address, key), "unable to authenticate")

	// A different key of the server is an attack, or a new server.
	fake, _ := signer(t)
	os.WriteFile(known, []byte(knownhosts.Line([]string{address}, fake.PublicKey())+"\n"), 0o600)
	refused(open("me@"+address, key), "key mismatch")

	for _, bad := range []string{"host", "me:pw@host", "@host", "me@"} {
		if _, err := newTunnel(bad, "", nil); err == nil {
			t.Errorf("%s is accepted", bad)
		}
	}
}
