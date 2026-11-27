package findings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCanonical(t *testing.T) {
	got, err := Canonical([]byte(` {"b": 1.0000000001, "a": [2, {"z":1,"y":"x"}], "stats": {"matched": 9}} `))
	require.NoError(t, err)
	require.Equal(t, `{"a":[2,{"y":"x","z":1}],"b":1}`, string(got))

	_, err = Canonical([]byte(`{"a":`))
	require.Error(t, err)
	_, err = Canonical([]byte(`{} {}`))
	require.Error(t, err)

	h1, err := HashAnswer([]byte(`{"x":1,"y":0.30000000000000004}`))
	require.NoError(t, err)
	h2, err := HashAnswer([]byte(`{"y":0.3,"x":1,"stats":{"wall":1}}`))
	require.NoError(t, err)
	require.Equal(t, h1, h2)
	require.Len(t, h1, 64)
	_, err = HashAnswer([]byte(`nope`))
	require.Error(t, err)
}

func TestSame(t *testing.T) {
	tests := []struct {
		name, a, b string
		want       bool
	}{
		{"floats within 1e-9", `{"v":0.1}`, `{"v":0.1000000000001}`, true},
		{"floats apart", `{"v":0.1}`, `{"v":0.1001}`, false},
		{"counts exact", `{"n":3}`, `{"n":4}`, false},
		{"counts equal", `{"n":3}`, `{"n":3}`, true},
		{"int vs float lexeme", `{"n":3}`, `{"n":3.0}`, true},
		{"stats ignored", `{"n":3,"stats":{"w":1}}`, `{"n":3,"stats":{"w":2}}`, true},
		{"inner stats kept", `{"a":{"stats":1}}`, `{"a":{"stats":2}}`, false},
		{"order of groups matters", `{"g":[1,2]}`, `{"g":[2,1]}`, false},
		{"key order does not", `{"a":1,"b":2}`, `{"b":2,"a":1}`, true},
		{"missing key", `{"a":1}`, `{"a":1,"b":2}`, false},
		{"type differs", `{"a":"1"}`, `{"a":1}`, false},
		{"null", `{"a":null}`, `{"a":null}`, true},
		{"bad json", `{`, `{}`, false},
		{"bad json b", `{}`, `{`, false},
		{"array length", `[1]`, `[1,2]`, false},
		{"non-array", `[1]`, `{"a":1}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { require.Equal(t, tt.want, Same([]byte(tt.a), []byte(tt.b))) })
	}
}

func TestLookup(t *testing.T) {
	doc := []byte(`{"a":[10,{"b/c":7}],"m~n":"x"}`)
	for ptr, want := range map[string]string{"/a/0": "10", "/a/1/b~1c": "7", "/m~0n": `"x"`} {
		got, err := Lookup(doc, ptr)
		require.NoError(t, err, ptr)
		require.Equal(t, want, string(got))
	}
	whole, err := Lookup(doc, "")
	require.NoError(t, err)
	require.Equal(t, string(doc), string(whole))
	for _, bad := range []string{"a", "/z", "/a/9", "/a/x", "/a/0/q", "/a/-1"} {
		_, err := Lookup(doc, bad)
		require.Error(t, err, bad)
	}
}
