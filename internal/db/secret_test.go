package db

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zalando/go-keyring"
)

// No test uses the credential store of this computer.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

func TestSecretKey(t *testing.T) {
	base := Config{Driver: "postgres", Host: "db", Port: 5432, User: "app", Database: "shop"}
	seen := map[string]Config{}
	for _, c := range []Config{
		base,
		{Driver: "mysql", Host: "db", Port: 5432, User: "app", Database: "shop"},
		{Driver: "postgres", Host: "db2", Port: 5432, User: "app", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 5433, User: "app", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "App", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app", Database: "Shop"},
		// The values contain characters that a key can use as a separator.
		{Driver: "postgres", Host: "db", Port: 5432, User: "app shop", Database: ""},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app", Database: " shop"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app/shop", Database: "x"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app", Database: "shop/x"},
		{Driver: "postgres", Host: "db", Port: 5432, User: `app" "shop`, Database: "x"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app", Database: `shop" "x`},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app\x00shop", Database: "x"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app", Database: "shop\x00x"},
		{Driver: "postgres", Host: "db:5432", Port: 1, User: "app", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 54321, User: "app", Database: "shop"},
		// Only the letters A to Z have no case in a host. A path keeps its case.
		{Driver: "postgres", Host: "microsoft.example", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "mİcrosoft.example", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "\u212aube.example", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "kube.example", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "/tmp/A", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "/tmp/a", User: "app", Database: "shop"},
		{Driver: "postgres", Host: `C:\tmp\A`, User: "app", Database: "shop"},
		{Driver: "postgres", Host: `C:\tmp\a`, User: "app", Database: "shop"},
		{Driver: "postgres", Host: "\xff", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "\xfe", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "\xff", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "\xfe", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "\ufffd", Database: "shop"},
	} {
		key := SecretKey(c)
		if other, ok := seen[key]; ok {
			t.Errorf("one key for %+v and %+v", c, other)
		}
		seen[key] = c
	}
	for _, c := range []Config{
		{Driver: "postgres", Host: "DB", User: "app", Database: "shop"},
		{Driver: "postgres", Host: "db", Port: 5432, User: "app", Database: "shop", TLS: "require", ReadOnly: true},
	} {
		if SecretKey(c) != SecretKey(base) {
			t.Errorf("a different key for %+v", c)
		}
	}
	for driver, port := range map[string]int{"postgres": 5432, "mysql": 3306} {
		if SecretKey(Config{Driver: driver, User: "u", Database: "d"}) !=
			SecretKey(Config{Driver: driver, Host: "LocalHost", Port: port, User: "u", Database: "d"}) {
			t.Errorf("%s: the defaults change the key", driver)
		}
	}
}

func TestPasswords(t *testing.T) {
	t.Cleanup(keyring.MockInit)
	c := Config{Driver: "mysql", User: "app", Database: "shop"}
	if pw, found, err := GetPassword(c); pw != "" || found || err != nil {
		t.Error(pw, found, err)
	}
	for _, want := range []string{"te st:/?#@%&=;", "", " é\n "} {
		if err := SetPassword(c, want); err != nil {
			t.Fatal(err)
		}
		if pw, found, err := GetPassword(c); pw != want || !found || err != nil {
			t.Errorf("%q %v %v, want %q", pw, found, err, want)
		}
	}
	other := c
	other.Host = "evil"
	if _, found, _ := GetPassword(other); found {
		t.Error("a different host finds the password")
	}
	// The store of Windows changes these.
	for _, bad := range []string{"a\x00", "a\xff"} {
		if SetPassword(c, bad) == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
	for range 2 { // a missing password is not an error
		if err := DeletePassword(c); err != nil {
			t.Error(err)
		}
	}
	if _, found, _ := GetPassword(c); found {
		t.Error("the password is not deleted")
	}
	broken := errors.New("broken")
	keyring.MockInitWithError(broken)
	_, found, err := GetPassword(c)
	if found || !errors.Is(err, broken) || !errors.Is(SetPassword(c, "x"), broken) || !errors.Is(DeletePassword(c), broken) {
		t.Error(found, err)
	}
}

func TestPasswordRefused(t *testing.T) {
	for err, want := range map[error]bool{
		nil:                             false,
		errors.New("28P01"):             false,
		&pgconn.PgError{Code: "28P01"}:  true,
		&pgconn.PgError{Code: "28000"}:  false, // for example, no pg_hba.conf entry
		&pgconn.PgError{Code: "3D000"}:  false,
		&mysql.MySQLError{Number: 1045}: true,
		&mysql.MySQLError{Number: 1049}: false,
		fmt.Errorf("x: %w", errors.Join(errors.New("no route"), &pgconn.PgError{Code: "28P01"})): true,
		// The try with TLS can have a different cause than the try without it.
		errors.Join(&pgconn.PgError{Code: "28000"}, &pgconn.PgError{Code: "28P01"}): true,
	} {
		if PasswordRefused(err) != want {
			t.Error(err, !want)
		}
	}
}

// The servers of compose.yaml refuse a wrong password.
func TestServerRefusesPassword(t *testing.T) {
	for _, driver := range []string{"postgres", "mysql"} {
		c := dockerConfig(t, driver)
		for _, pw := range []string{"", "s3cret-wrong"} {
			d, err := Open(t.Context(), c, pw)
			if err == nil {
				d.Close()
			}
			if !PasswordRefused(err) {
				t.Errorf("%s: %v", driver, err)
			}
		}
	}
}
