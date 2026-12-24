package db

import (
	"strings"
	"testing"
)

func TestAddress(t *testing.T) {
	a, err := ParseAddress("mongodb+srv://us%40er:p/a@s:s@cluster0.abc.mongodb.net/shop?retryWrites=true&w=majority")
	if err != nil || a.User != "us@er" || !a.SRV {
		t.Fatalf("%+v %v", a, err)
	}
	a, err = ParseAddress("mongodb://app:p/a@s:s@h1:27017,h2:27018/shop?AuthSource=admin&readPreferenceTags=dc:a&readPreferenceTags=dc:b")
	if err != nil || a.User != "app" || a.Password != "p/a@s:s" || a.Hosts != "h1:27017,h2:27018" || a.DB != "shop" || a.AuthDB() != "admin" {
		t.Fatalf("%+v %v", a, err)
	}
	if s := a.String(); strings.Contains(s, "p/a") || strings.Contains(s, "app") ||
		s != "mongodb://h1:27017,h2:27018/shop?AuthSource=admin&readPreferenceTags=dc%3Aa&readPreferenceTags=dc%3Ab" {
		t.Error(s)
	}
	full := a.Full("a b", "te st:/?#@%&=;")
	if b, err := ParseAddress(full); err != nil || b.User != "a b" || b.Password != "te st:/?#@%&=;" || b.Hosts != a.Hosts {
		t.Errorf("%s: %+v %v", full, b, err)
	}
	a.Set("authsource", "other")
	if a.AuthDB() != "other" || len(a.Opts) != 2 {
		t.Errorf("%+v", a.Opts)
	}
	if a, err = ParseAddress(""); err != nil || a.String() != "mongodb://localhost:27017/" {
		t.Error(a, err)
	}
	for _, s := range []string{"http://x", "mongodb://", "mongodb://a b", "mongodb://u:p?s@host/"} {
		if _, err := ParseAddress(s); err == nil {
			t.Errorf("%q is accepted", s)
		}
	}
	key := func(uri, user string) string { return SecretKey(Config{Driver: "mongodb", URI: uri, User: user}) }
	if key("mongodb://A:1,b:2/", "u") != key("mongodb://b:2,a:1/?authSource=admin&tls=true", "u") {
		t.Error("the same place has two keys")
	}
	if key("mongodb://a/", "u") == key("mongodb://b/", "u") || key("mongodb://a/", "u") == key("mongodb://a/", "v") {
		t.Error("two places have the same key")
	}
	if a, _ := ParseAddress("mongodb://h/?tlsCertificateKeyFilePassword=x"); a.Secret() == "" {
		t.Error("the secret option is not found")
	}
}
