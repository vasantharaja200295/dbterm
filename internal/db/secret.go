package db

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zalando/go-keyring"
)

const secretService = "dbterm"

// SecretKey returns the name of the password in the credential store. Settings
// that connect to the same place have the same key. The key is a hash, because
// Windows ignores the letter case of a name, and the length has a limit.
func SecretKey(c Config) string {
	if c.Driver == "mongodb" {
		a, _ := ParseAddress(c.URI)
		return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %t %q %q %q", c.Driver, a.SRV, a.HostList(), c.User, a.AuthDB())))
	}
	c = withDefaults(c)
	// The quotes keep the values apart.
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q %d %q %q", c.Driver, lowerHost(c.Host), c.Port, c.User, c.Database)))
}

// lowerHost changes only the letters A to Z. strings.ToLower also changes "İ"
// to "i", and these are two different hosts. A host with a slash is the folder
// of a PostgreSQL socket, and the letter case of a path can matter.
func lowerHost(host string) []byte {
	b := []byte(host)
	if strings.ContainsAny(host, `/\`) {
		return b
	}
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return b
}

// GetPassword reads the password from the credential store. The store can show
// its own window and wait for the user.
func GetPassword(c Config) (pw string, found bool, err error) {
	pw, err = keyring.Get(secretService, SecretKey(c))
	if errors.Is(err, keyring.ErrNotFound) {
		return "", false, nil
	}
	return pw, err == nil, err
}

// SetPassword writes the password to the credential store.
func SetPassword(c Config, pw string) error {
	// The library reads such a value from the store of Windows as UTF-16.
	if !utf8.ValidString(pw) || strings.Contains(pw, "\x00") {
		return errors.New("the credential store cannot keep this password")
	}
	return keyring.Set(secretService, SecretKey(c), pw)
}

// DeletePassword removes the password from the credential store. A missing
// password is not an error.
func DeletePassword(c Config) error {
	err := keyring.Delete(secretService, SecretKey(c))
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// PasswordRefused tells if the server did not accept the password. It looks at
// all tries of a connect: the try with TLS can have a different cause than the
// try without it. The PostgreSQL code 28000 does not count, because it has many
// causes, for example no entry in pg_hba.conf.
func PasswordRefused(err error) bool {
	switch err := err.(type) {
	case *pgconn.PgError:
		return err.Code == "28P01"
	case *mysql.MySQLError:
		return err.Number == 1045
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(err.Unwrap(), PasswordRefused)
	case interface{ Unwrap() error }:
		return PasswordRefused(err.Unwrap())
	}
	return false
}
