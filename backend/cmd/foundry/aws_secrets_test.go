package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"os"
	"strings"
	"testing"
	"time"

	gomysql "github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/host/local/awssecrets"
)

// RDS rotated the password: a connection refused with the one cached reads
// the secret again and connects with the new one.
func TestRotatingConnector(t *testing.T) {
	rootDSN := os.Getenv("HELIX_TEST_ROOT_DSN")
	if rootDSN == "" {
		t.Skip("no test MySQL: set HELIX_TEST_ROOT_DSN")
	}
	root, err := sql.Open("mysql", rootDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, stmt := range []string{
		"DROP USER IF EXISTS 'foundry_rotated'@'%'",
		"CREATE USER 'foundry_rotated'@'%' IDENTIFIED BY 'second-password'",
	} {
		if _, err := root.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = root.Exec("DROP USER IF EXISTS 'foundry_rotated'@'%'") })

	fake := &fakeSecretsManager{values: map[string]string{"rds": `{"username":"foundry_rotated","password":"first-password"}`}}
	creds := &awssecrets.DBCredentials{Secrets: awssecrets.Secrets{API: fake}, ID: "rds", TTL: time.Hour}
	// The first password is cached; then RDS rotates it.
	if _, p, err := creds.Get(context.Background(), false); err != nil || p != "first-password" {
		t.Fatalf("first = %q, %v", p, err)
	}
	fake.values["rds"] = `{"username":"foundry_rotated","password":"second-password"}`

	rootCfg, err := gomysql.ParseDSN(rootDSN)
	if err != nil {
		t.Fatal(err)
	}
	dsn := "nobody@tcp(" + rootCfg.Addr + ")/"
	db, err := openDBWith(context.Background(), dsn, func(mc *gomysql.Config) (driver.Connector, error) {
		return rotatingConnector{cfg: mc, creds: creds}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var user string
	if err := db.QueryRow("SELECT CURRENT_USER()").Scan(&user); err != nil || !strings.HasPrefix(user, "foundry_rotated@") {
		t.Fatalf("connected as %q, %v", user, err)
	}
}
