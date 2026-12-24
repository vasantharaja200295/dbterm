package db

import (
	"errors"
	"net/url"
	"slices"
	"strings"
)

// Address is a MongoDB connection string. The password is never a part of the
// text that the app saves.
type Address struct {
	SRV            bool
	User, Password string
	Hosts, DB      string
	Opts           url.Values
}

// ParseAddress reads a connection string, or only the hosts.
func ParseAddress(s string) (Address, error) {
	var a Address
	s = strings.TrimSpace(s)
	scheme, rest, ok := strings.Cut(s, "://")
	switch {
	case !ok:
		rest = s
	case strings.EqualFold(scheme, "mongodb+srv"):
		a.SRV = true
	case !strings.EqualFold(scheme, "mongodb"):
		return a, errors.New("The address must start with mongodb:// or mongodb+srv://")
	}
	rest, query, _ := strings.Cut(rest, "?")
	if strings.Contains(query, "@") { // the rest of a password must not go into a file
		return a, errors.New("The password has a \"?\" or the options have an \"@\". Write %3F or %40")
	}
	// A password without %-codes can have "/", so look for the last "@".
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		user, password, _ := strings.Cut(rest[:at], ":")
		a.User, a.Password, rest = unescape(user), unescape(password), rest[at+1:]
	}
	a.Hosts, a.DB, _ = strings.Cut(rest, "/")
	a.DB = unescape(a.DB)
	var err error
	if a.Opts, err = url.ParseQuery(query); err != nil {
		return a, errors.New("The options after ? in the address are not valid")
	}
	if a.Hosts == "" {
		if ok {
			return a, errors.New("The address has no host")
		}
		a.Hosts = "localhost:27017"
	}
	if strings.ContainsAny(a.Hosts, " \t\"'<>\\") {
		return a, errors.New("The host is not valid")
	}
	return a, nil
}

func unescape(s string) string {
	if t, err := url.PathUnescape(s); err == nil {
		return t
	}
	return s
}

func (a Address) key(name string) string {
	for k := range a.Opts {
		if strings.EqualFold(k, name) {
			return k
		}
	}
	return name
}

// Get returns an option. The letter case of the name does not count.
func (a Address) Get(name string) string { return a.Opts.Get(a.key(name)) }

// Set changes an option, or removes it if the value is "".
func (a *Address) Set(name, value string) {
	if a.Opts == nil {
		a.Opts = url.Values{}
	}
	a.Opts.Del(a.key(name))
	if value != "" {
		a.Opts.Set(name, value)
	}
}

// Secret returns the name of an option that has a secret, or "". Such an
// address must not go into a file.
func (a Address) Secret() string {
	for k, v := range a.Opts {
		if strings.EqualFold(k, "tlsCertificateKeyFilePassword") || strings.EqualFold(k, "sslClientCertificateKeyPassword") ||
			strings.EqualFold(k, "proxyPassword") ||
			strings.EqualFold(k, "authMechanismProperties") && strings.Contains(strings.ToUpper(strings.Join(v, ",")), "TOKEN:") {
			return k
		}
	}
	return ""
}

// String writes the address without the user and the password.
func (a Address) String() string { return a.text("") }

// Full writes the address with the login, for the driver only.
func (a Address) Full(user, password string) string {
	if user == "" {
		return a.text("")
	}
	login := escape(user)
	if password != "" {
		login += ":" + escape(password)
	}
	return a.text(login + "@")
}

func (a Address) text(login string) string {
	s := "mongodb://"
	if a.SRV {
		s = "mongodb+srv://"
	}
	s += login + a.Hosts + "/" + escape(a.DB)
	if len(a.Opts) > 0 {
		s += "?" + a.Opts.Encode()
	}
	return s
}

// escape writes all bytes except letters, digits and a few marks as %-codes.
func escape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

// AuthDB is the database that has the user.
func (a Address) AuthDB() string {
	if s := a.Get("authSource"); s != "" {
		return s
	}
	if a.DB != "" {
		return a.DB
	}
	return "admin"
}

// HostList returns the hosts in lower case and in order.
func (a Address) HostList() string {
	hosts := strings.Split(string(lowerHost(a.Hosts)), ",")
	slices.Sort(hosts)
	return strings.Join(hosts, ",")
}
