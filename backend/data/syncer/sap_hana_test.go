package syncer

import (
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	hdb "github.com/SAP/go-hdb/driver"

	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// sapHanaFixture is a syncer over an SAP HANA connector reading a fresh
// schema of FOUNDRY_LIVE_SAP_HANA's database (connector's TestSAPHanaLive
// says its JSON), as a user with SELECT on it whose password is the
// fixture's sealed secret; exec runs SQL as the admin.
func sapHanaFixture(t *testing.T, code, cursors string) (fixture, func(string), string) {
	t.Helper()
	raw := os.Getenv("FOUNDRY_LIVE_SAP_HANA")
	if raw == "" {
		t.Skip("FOUNDRY_LIVE_SAP_HANA is not set")
	}
	var creds struct {
		Host          string `json:"host"`
		Port          int    `json:"port"`
		AdminUser     string `json:"admin_user"`
		AdminPassword string `json:"admin_password"`
		DisableTLS    bool   `json:"disable_tls"`
	}
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		t.Fatalf("FOUNDRY_LIVE_SAP_HANA: %v", err)
	}
	cfg := hdb.NewConnectorConfig()
	cfg.Host, cfg.Username, cfg.Password = net.JoinHostPort(creds.Host, strconv.Itoa(creds.Port)), creds.AdminUser, creds.AdminPassword
	if !creds.DisableTLS {
		cfg.TLSConfig = &tls.Config{ServerName: creds.Host, MinVersion: tls.VersionTLS12}
	}
	c, err := hdb.NewConfigConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	tag := strings.ToUpper(hex.EncodeToString(suffix))
	schema, user, password := "SYNCER_"+tag, "SYNCER_U_"+tag, "Sy-"+hex.EncodeToString(suffix)+"-Pw9"
	t.Cleanup(func() {
		_, _ = db.Exec(`DROP SCHEMA "` + schema + `" CASCADE`)
		_, _ = db.Exec("DROP USER " + user + " CASCADE")
		_ = db.Close()
	})
	exec := func(stmt string) {
		t.Helper()
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	exec(`CREATE SCHEMA "` + schema + `"`)
	exec("CREATE USER " + user + ` PASSWORD "` + password + `" NO FORCE_FIRST_PASSWORD_CHANGE`)
	exec(`GRANT SELECT ON SCHEMA "` + schema + `" TO ` + user)
	settings := map[string]any{"host": creds.Host, "port": creds.Port, "user": user, "schemas": []string{schema}, "disable_tls": creds.DisableTLS,
		"cursor_columns": json.RawMessage(strings.ReplaceAll(cursors, "SCHEMA", schema))}
	encoded, _ := json.Marshal(settings)
	f := newFixture(t, "http://unused", "sap_hana", string(encoded), plan{code: code})
	conn := f.store.connectors["conn-1"]
	if conn.SecretCiphertext, conn.SecretKeyID, err = f.syncer.Keys.Seal([]byte(password), connector.SecretContext("conn-1")); err != nil {
		t.Fatal(err)
	}
	return f, exec, schema
}

// TestSAPHanaSyncs runs SAP HANA through the syncer: Pro reads every table
// in full, then follows the table with an integer cursor by change reads (a
// new and an updated row merge, the others stay) while the table without
// one is read in full again.
func TestSAPHanaSyncs(t *testing.T) {
	f, exec, schema := sapHanaFixture(t, "pro", `{"SCHEMA.ORDERS":"VERSION"}`)
	q := func(table string) string { return `"` + schema + `".` + table }
	exec("CREATE COLUMN TABLE " + q("CUSTOMERS") + " (ID INTEGER PRIMARY KEY, NAME NVARCHAR(50))")
	exec("CREATE COLUMN TABLE " + q("ORDERS") + " (ID INTEGER PRIMARY KEY, CUSTOMER_ID INTEGER REFERENCES " + q("CUSTOMERS") +
		" (ID), TOTAL DECIMAL(10,2), VERSION BIGINT NOT NULL)")
	exec("INSERT INTO " + q("CUSTOMERS") + " VALUES (1, 'Ada')")
	exec("INSERT INTO " + q("CUSTOMERS") + " VALUES (2, 'Grace')")
	exec("INSERT INTO " + q("ORDERS") + " VALUES (1, 1, 10.5, 1)")
	exec("INSERT INTO " + q("ORDERS") + " VALUES (2, 2, 20, 2)")
	res := f.run(t, "sync-1")
	if res.Mode != model.ConnectorSyncFull || len(f.store.tables) != 2 {
		t.Fatalf("mode = %s, tables = %d", res.Mode, len(f.store.tables))
	}
	if rows := f.snapshotRows(t, schema+".CUSTOMERS"); !slices.Equal(rows, []string{`{"ID":1,"NAME":"Ada"}`, `{"ID":2,"NAME":"Grace"}`}) {
		t.Fatalf("customers = %v", rows)
	}
	exec("UPDATE " + q("ORDERS") + " SET TOTAL = 11.25, VERSION = 3 WHERE ID = 1")
	exec("INSERT INTO " + q("ORDERS") + " VALUES (3, 2, 30, 4)")
	exec("UPDATE " + q("CUSTOMERS") + " SET NAME = 'Ada L' WHERE ID = 1")
	res = f.run(t, "sync-2")
	if res.Mode != model.ConnectorSyncChanges {
		t.Fatalf("mode = %s", res.Mode)
	}
	if orders := f.snapshotRows(t, schema+".ORDERS"); !slices.Equal(orders, []string{`{"ID":1,"CUSTOMER_ID":1,"TOTAL":"11.25","VERSION":3}`,
		`{"ID":2,"CUSTOMER_ID":2,"TOTAL":"20.00","VERSION":2}`, `{"ID":3,"CUSTOMER_ID":2,"TOTAL":"30.00","VERSION":4}`}) {
		t.Fatalf("orders = %v", orders)
	}
	if rows := f.snapshotRows(t, schema+".CUSTOMERS"); !slices.Contains(rows, `{"ID":1,"NAME":"Ada L"}`) {
		t.Fatalf("customers = %v", rows)
	}
}

// SAP HANA is a Pro kind: a Free workspace's sync is refused before the
// database is dialed.
func TestSAPHanaNeedsPro(t *testing.T) {
	f := newFixture(t, "http://unused", "sap_hana", `{"host":"hana.example.com","port":443,"user":"U"}`, plan{code: "free"})
	if _, err := f.syncer.Run(t.Context(), f.sync); err == nil || !strings.Contains(err.Error(), "Pro") {
		t.Fatalf("a Free workspace synced SAP HANA: %v", err)
	}
}
