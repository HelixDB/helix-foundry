package connector

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"
)

// mysqlLockedTable is a table t of one row that answers no read until the
// returned func runs: what a long scan that finds nothing looks like.
func mysqlLockedTable(t *testing.T) (Kind, Source, func()) {
	t.Helper()
	database := mysqlFixture(t)
	seedMySQL(t, database, "CREATE TABLE silent (id INT PRIMARY KEY); INSERT INTO silent VALUES (1)")
	db, err := sql.Open("mysql", "root:helix@tcp("+testMySQLAddr+")/"+database)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	unlock := func() { _ = conn.Close(); _ = db.Close() }
	t.Cleanup(unlock)
	if _, err := conn.ExecContext(context.Background(), "LOCK TABLES silent WRITE"); err != nil {
		t.Fatal(err)
	}
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	return kind, mysqlSource(t, kind, map[string]any{"database": database}, "c"), unlock
}

// A statement may say nothing for minutes while MySQL looks for its first
// row, which no timeout on the silence may take for a server that is gone.
// This one waits past 30 seconds, what such a timeout once was.
func TestMySQLReadOutlastsSilence(t *testing.T) {
	t.Parallel()
	kind, src, unlock := mysqlLockedTable(t)
	timer := time.AfterFunc(32*time.Second, unlock)
	defer timer.Stop()
	start, w := time.Now(), &mysqlRawRows{}
	if _, err := kind.Sync(context.Background(), src, Table{Name: "silent"}, w); err != nil {
		t.Fatalf("read after %s: %v", time.Since(start), err)
	}
	if len(w.rows) != 1 || time.Since(start) < 31*time.Second {
		t.Fatalf("read %d rows after %s, want the one row once the silence ended", len(w.rows), time.Since(start))
	}
}

// What ends a silent read in place of a timeout: the sync's own context, and
// TCP keepalives once the server's host is gone.
func TestMySQLSilentReadEnds(t *testing.T) {
	t.Parallel()
	t.Run("with its context", func(t *testing.T) {
		kind, src, _ := mysqlLockedTable(t)
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err := kind.Sync(ctx, src, Table{Name: "silent"}, &mysqlRawRows{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("read error = %v, want the context's", err)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Fatalf("the read went on %s after its context ended", took)
		}
	})
	t.Run("by keepalives of a dead peer", func(t *testing.T) {
		conn, err := Guard{AllowPrivate: true}.DialContext(context.Background(), "tcp", testMySQLAddr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		raw, err := conn.(*net.TCPConn).SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var on int
		var sockErr error
		if err := raw.Control(func(fd uintptr) {
			on, sockErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_KEEPALIVE)
		}); err != nil || sockErr != nil || on == 0 {
			t.Fatalf("SO_KEEPALIVE = %d (%v, %v), want it on", on, err, sockErr)
		}
	})
}

// A host that takes the connection and never greets it is no slow read:
// signing in stays bounded.
func TestMySQLConnectEnds(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	kind := kindOf(t, NewCatalog(DefaultEndpoints(), Guard{AllowPrivate: true}, S3Options{}, EventsOptions{}), "mysql")
	src := Source{Settings: mustJSON(t, map[string]any{"host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port,
		"database": "d", "user": "u", "disable_tls": true}), Secret: "helix"}
	ctx, cancel := context.WithTimeout(context.Background(), mysqlConnectWithin+10*time.Second)
	defer cancel()
	var refused *RefusedError
	if _, err := kind.Sync(ctx, src, Table{Name: "t"}, &mysqlRawRows{}); !errors.As(err, &refused) || ctx.Err() != nil {
		t.Fatalf("read error = %v, want a connection refused within %s", err, mysqlConnectWithin)
	}
}
