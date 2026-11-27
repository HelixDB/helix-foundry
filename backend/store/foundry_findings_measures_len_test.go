package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// findings.StoredLen is how long a JSON column counts an answer: never less than MySQL's own count.
func TestStoredLenIsNoLessThanTheJSONColumns(t *testing.T) {
	for name, raw := range map[string]string{
		"objects":  `{"kind":"query","result":{"groups":[{"key":"a, b","values":3,"results":{"count":3.0}},{"key":null,"values":1}]},"stats":{"matched":0}}`,
		"strings":  `{"k":"quote \" and \\ and , and :","u":"é☃","n":-12.5}`,
		"spaced":   "{ \"a\" : [ 1 , 2 ,\n 3 ] }",
		"repeated": `[` + strings.TrimSuffix(strings.Repeat(`{"a":1,"b":"x"},`, 300), ",") + `]`,
	} {
		require.True(t, json.Valid([]byte(raw)), name)
		var n int
		require.NoError(t, testDB.QueryRowContext(context.Background(), `SELECT LENGTH(CAST(? AS JSON))`, raw).Scan(&n), name)
		require.GreaterOrEqual(t, findings.StoredLen([]byte(raw)), n, name)
		require.LessOrEqual(t, findings.StoredLen([]byte(raw)), n+n/50, name+": and close to it")
	}
}
