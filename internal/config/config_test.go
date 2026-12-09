package config

import (
	"net/url"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestCredentialEncoding(t *testing.T) {
	t.Setenv("MYSQL_PASSWORD", "special@pass:/?&%")
	t.Setenv("POSTGRES_PASSWORD", "special@pass:/?&%")
	db, err := LoadDatabases()
	if err != nil {
		t.Fatal(err)
	}
	sql, err := mysql.ParseDSN(db.MySQLDSN(false))
	if err != nil || sql.Passwd != "special@pass:/?&%" || sql.MultiStatements {
		t.Fatalf("unexpected MySQL DSN settings, error %v", err)
	}
	u, err := url.Parse(db.PostgresURL())
	if err != nil {
		t.Fatal(err)
	}
	if password, _ := u.User.Password(); password != "special@pass:/?&%" {
		t.Fatal("PostgreSQL password did not round trip")
	}
}

func TestRejectInvalidSettings(t *testing.T) {
	t.Setenv("REDIS_DB", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("accepted negative REDIS_DB")
	}
}
