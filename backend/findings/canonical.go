package findings

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// floatDigits is how many significant digits a float keeps in a canonical
// answer, so a re-run that sums in another order hashes the same.
const floatDigits = 9

// floatTolerance is the relative difference Same allows between floats.
const floatTolerance = 1e-9

func decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("answer is not JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("answer holds more than one JSON value")
	}
	return v, nil
}

func isInteger(n json.Number) bool { return !strings.ContainsAny(string(n), ".eE") }

// Canonical writes an answer in the form its hash is taken over: object
// keys sorted, no whitespace, floats to 9 significant digits, and no
// top-level "stats" (what a read spent differs between runs).
//
//	Canonical(`{"b":1.0000000001,"a":[2],"stats":{"matched":9}}`) // {"a":[2],"b":1}
func Canonical(raw []byte) ([]byte, error) {
	v, err := decode(raw)
	if err != nil {
		return nil, err
	}
	if m, ok := v.(map[string]any); ok {
		delete(m, "stats")
	}
	var out bytes.Buffer
	if err := writeCanonical(&out, v); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeCanonical(out *bytes.Buffer, v any) error {
	switch v := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case string:
		enc, err := json.Marshal(v)
		if err != nil {
			return err
		}
		out.Write(enc)
	case json.Number:
		if isInteger(v) {
			out.WriteString(string(v))
			return nil
		}
		f, err := v.Float64()
		if err != nil {
			return fmt.Errorf("number %q: %w", v, err)
		}
		out.WriteString(strconv.FormatFloat(f, 'g', floatDigits, 64))
	case []any:
		out.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeCanonical(out, e); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			enc, err := json.Marshal(k)
			if err != nil {
				return err
			}
			out.Write(enc)
			out.WriteByte(':')
			if err := writeCanonical(out, v[k]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("unexpected %T in an answer", v)
	}
	return nil
}

// HashAnswer is the SHA-256 of an answer's canonical form, as lowercase
// hex: an attestation (a replay compares structurally with Same, which
// tolerates what Canonical rounds).
func HashAnswer(raw []byte) (string, error) {
	c, err := Canonical(raw)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(c)
	return hex.EncodeToString(sum[:]), nil
}

// Same reports whether two answers agree structurally: exactly on counts,
// ids, strings and group values (integers), within a relative 1e-9 on floats.
// A top-level "stats" is ignored. Anything that doesn't parse differs.
//
//	Same(`{"v":0.1}`, `{"v":0.1000000000001}`) // true
//	Same(`{"n":3}`, `{"n":4}`)                  // false
func Same(a, b []byte) bool {
	va, err := decode(a)
	if err != nil {
		return false
	}
	vb, err := decode(b)
	if err != nil {
		return false
	}
	if ma, ok := va.(map[string]any); ok {
		delete(ma, "stats")
	}
	if mb, ok := vb.(map[string]any); ok {
		delete(mb, "stats")
	}
	return same(va, vb)
}

// Within reports whether part is a piece of whole: every path part names holds the same value in whole (arrays and
// scalars as Same compares them, objects by the keys part names). It is how a proof cites the one entry of a large
// answer its claim uses, and still holds the engine to that entry.
//
//	Within(`{"ends":{"A":"2026-10-27","B":"2026-10-01"},"measures":[1,2]}`, `{"ends":{"A":"2026-10-27"}}`) // true
//	Within(`{"ends":{"A":"2026-10-27"}}`, `{"ends":{"A":"2026-10-26"}}`)                                    // false
func Within(whole, part []byte) bool {
	vw, err := decode(whole)
	if err != nil {
		return false
	}
	vp, err := decode(part)
	if err != nil {
		return false
	}
	return within(vw, vp)
}

func within(whole, part any) bool {
	p, ok := part.(map[string]any)
	if !ok {
		return same(whole, part)
	}
	w, ok := whole.(map[string]any)
	if !ok {
		return false
	}
	for k, vp := range p {
		if vw, ok := w[k]; !ok || !within(vw, vp) {
			return false
		}
	}
	return true
}

func same(a, b any) bool {
	switch a := a.(type) {
	case json.Number:
		b, ok := b.(json.Number)
		if !ok {
			return false
		}
		if isInteger(a) && isInteger(b) {
			return a == b
		}
		fa, errA := a.Float64()
		fb, errB := b.Float64()
		if errA != nil || errB != nil {
			return false
		}
		return math.Abs(fa-fb) <= floatTolerance*math.Max(math.Abs(fa), math.Abs(fb))
	case []any:
		b, ok := b.([]any)
		return ok && len(a) == len(b) && func() bool {
			for i := range a {
				if !same(a[i], b[i]) {
					return false
				}
			}
			return true
		}()
	case map[string]any:
		b, ok := b.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for k, va := range a {
			vb, ok := b[k]
			if !ok || !same(va, vb) {
				return false
			}
		}
		return true
	default:
		return a == b
	}
}

// Lookup finds the value a JSON pointer (RFC 6901) names in a document.
//
//	Lookup(`{"a":[10,20]}`, "/a/1") // 20
func Lookup(doc []byte, pointer string) (json.RawMessage, error) {
	if pointer == "" {
		return slices.Clone(doc), nil
	}
	if pointer[0] != '/' {
		return nil, fmt.Errorf("pointer %q must start with /", pointer)
	}
	cur := json.RawMessage(doc)
	for _, part := range strings.Split(pointer[1:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		trimmed := bytes.TrimSpace(cur)
		switch {
		case len(trimmed) > 0 && trimmed[0] == '{':
			var m map[string]json.RawMessage
			if err := json.Unmarshal(trimmed, &m); err != nil {
				return nil, err
			}
			next, ok := m[part]
			if !ok {
				return nil, fmt.Errorf("pointer %q: no %q", pointer, part)
			}
			cur = next
		case len(trimmed) > 0 && trimmed[0] == '[':
			var s []json.RawMessage
			if err := json.Unmarshal(trimmed, &s); err != nil {
				return nil, err
			}
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(s) {
				return nil, fmt.Errorf("pointer %q: no element %q", pointer, part)
			}
			cur = s[i]
		default:
			return nil, fmt.Errorf("pointer %q: %q is not in a container", pointer, part)
		}
	}
	return cur, nil
}
