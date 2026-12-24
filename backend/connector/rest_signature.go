package connector

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// restSignature names the headers of a request signed with HMAC-SHA256.
type restSignature struct {
	KeyHeader       string `json:"key_header"`
	TimestampHeader string `json:"timestamp_header"`
	SignatureHeader string `json:"signature_header"`
}

var restHeaderName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)

func (s restSignature) valid() bool {
	reserved := []string{"accept", "authorization", "connection", "content-length", "content-type", "cookie", "host", "idempotency-key", "transfer-encoding", "user-agent"}
	var seen []string
	for _, name := range []string{s.KeyHeader, s.TimestampHeader, s.SignatureHeader} {
		lower := strings.ToLower(name)
		if !restHeaderName.MatchString(name) || slices.Contains(reserved, lower) || slices.Contains(seen, lower) {
			return false
		}
		seen = append(seen, lower)
	}
	return true
}

// sign signs "METHOD\nURL\nbody\nunix-seconds" with the secret half of a
// key:secret credential. The secret is never sent.
func (s restSignature) sign(req *http.Request, body []byte, credential string, now time.Time) {
	key, secret, _ := strings.Cut(credential, ":")
	timestamp := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(req.Method + "\n" + req.URL.String() + "\n" + string(body) + "\n" + timestamp))
	req.Header.Set(s.KeyHeader, key)
	req.Header.Set(s.TimestampHeader, timestamp)
	req.Header.Set(s.SignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	// Some APIs that sign requests also refuse a generic client name.
	req.Header.Set("User-Agent", "Helix-Foundry")
}
