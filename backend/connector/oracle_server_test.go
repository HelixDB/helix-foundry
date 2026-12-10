package connector

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestOracleServerNetworkEncryption connects to compose.test.yaml's Oracle
// Database Free (HELIX_TEST_ORACLE, host:port/service; its profile is
// oracle) without TLS, as the connector does: the session runs under
// Native Network Encryption and its checksums.
func TestOracleServerNetworkEncryption(t *testing.T) {
	addr := os.Getenv("HELIX_TEST_ORACLE")
	if addr == "" {
		t.Skip("HELIX_TEST_ORACLE is not set (compose.test.yaml's oracle, --profile oracle: 127.0.0.1:1523/FREEPDB1)")
	}
	hostPort, service, _ := strings.Cut(addr, "/")
	host, portText, _ := strings.Cut(hostPort, ":")
	port, _ := strconv.Atoi(portText)
	k := &oracleKind{guard: Guard{AllowPrivate: true}}
	s := OracleSettings{Host: host, Port: port, ServiceName: service, User: "system", DisableTLS: true}
	db, conn, err := k.conn(t.Context(), s, "Helix-test-1", oraclePrefetch)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer conn.Close()
	rows, err := conn.QueryContext(t.Context(), `SELECT network_service_banner FROM v$session_connect_info WHERE sid = SYS_CONTEXT('USERENV', 'SID')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var banners []string
	for rows.Next() {
		var banner string
		if err := rows.Scan(&banner); err != nil {
			t.Fatal(err)
		}
		banners = append(banners, banner)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(banners, "\n")
	if !strings.Contains(all, "Encryption service adapter") || !strings.Contains(all, "Crypto-checksumming service adapter") {
		t.Fatalf("the session is not encrypted and checksummed:\n%s", all)
	}
}
