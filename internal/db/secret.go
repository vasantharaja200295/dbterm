package db

import (
	"crypto/sha256"
	"errors"
	"fmt"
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
	c = withDefaults(c)
	host := strings.ToLower(c.Host)
	// The quotes keep the values apart.
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q %d %q %q", c.Driver, host, c.Port, c.User, c.Database)))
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

// PasswordRefused tells if the server did not accept the user or the password.
func PasswordRefused(err error) bool {
	var pg *pgconn.PgError
	var my *mysql.MySQLError
	return errors.As(err, &pg) && strings.HasPrefix(pg.Code, "28") ||
		errors.As(err, &my) && my.Number == 1045
}
