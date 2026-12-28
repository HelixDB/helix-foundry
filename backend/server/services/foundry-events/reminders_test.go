package foundryevents

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/sendtoken"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// nextSend is when the fake backend says an address's next reminder goes.
var nextSend = time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)

func (b *fakeBackend) CreateFoundryReminder(ctx context.Context, req *foundryv1.CreateFoundryReminderRequest) (
	*foundryv1.CreateFoundryReminderResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	actor, _ := ports.ActorFrom(ctx)
	b.reminderCalls, b.reminderActors = append(b.reminderCalls, req), append(b.reminderActors, actor)
	if b.reminderErr != nil {
		return nil, b.reminderErr
	}
	return &foundryv1.CreateFoundryReminderResponse{NextSendAt: timestamppb.New(nextSend), Again: b.reminderAgain}, nil
}

func (b *fakeBackend) StopFoundryReminders(ctx context.Context, req *foundryv1.StopFoundryRemindersRequest) (
	*foundryv1.StopFoundryRemindersResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	actor, _ := ports.ActorFrom(ctx)
	b.reminderCalls, b.reminderActors = append(b.reminderCalls, req), append(b.reminderActors, actor)
	if b.reminderErr != nil {
		return nil, b.reminderErr
	}
	return &foundryv1.StopFoundryRemindersResponse{}, nil
}

func (b *fakeBackend) reminderCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.reminderCalls)
}

const (
	remindPath = "/v1/reminders"
	stopPath   = "/v1/reminders/stop"
	siteSecret = "5f1c0e9a7b3d2846c1e0f9a8b7d6c5e45f1c0e9a7b3d2846c1e0f9a8b7d6c5e4"
	remindBody = `{"email":"ada@example.com","time_zone":"Europe/London","consent":"remind-v1"}`
)

// remind is a request of the site's to path, bearing its secret, from address.
func remind(path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+siteSecret)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Forwarded-For", address)
	return r
}

// The site's requests reach the backend as the door's, with the SHA-256 of
// its bearer, and come back in snake_case.
func TestReminders(t *testing.T) {
	t.Run("schedules reminders", func(t *testing.T) {
		d := newDoor(t, nil)
		rec := d.do(remind(remindPath, remindBody))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		assert.JSONEq(t, `{"next_send_at":"2026-11-11T09:00:00Z","again":false}`, rec.Body.String())
		require.Equal(t, 1, d.backend.reminderCount())
		got := d.backend.reminderCalls[0].(*foundryv1.CreateFoundryReminderRequest)
		assert.True(t, proto.Equal(&foundryv1.CreateFoundryReminderRequest{
			SecretSha256: sendtoken.Hash(siteSecret), Email: "ada@example.com", TimeZone: "Europe/London", Consent: "remind-v1",
		}, got), "%v", got)
		assert.Equal(t, ports.Actor{Source: ports.SourceEventSource}, d.backend.reminderActors[0], "the door's, of no one")
		assert.Zero(t, d.backend.lookups.Load()+d.backend.sends.Load(), "no send token is looked up")
	})
	t.Run("passes the site's client on", func(t *testing.T) {
		d := newDoor(t, nil)
		rec := d.do(remind(remindPath, `{"email":"ada@example.com","time_zone":"UTC","consent":"remind-v1","client":"q3ZyY1J8b0m2Xw"}`))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "q3ZyY1J8b0m2Xw", d.backend.reminderCalls[0].(*foundryv1.CreateFoundryReminderRequest).GetClient())
	})
	t.Run("answers a schedule running", func(t *testing.T) {
		d := newDoor(t, nil)
		d.backend.reminderAgain = true
		rec := d.do(remind(remindPath, remindBody))
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"next_send_at":"2026-11-11T09:00:00Z","again":true}`, rec.Body.String())
	})
	t.Run("stops reminders", func(t *testing.T) {
		d := newDoor(t, nil)
		rec := d.do(remind(stopPath, `{"email":"ada@example.com"}`))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `{}`, rec.Body.String())
		got := d.backend.reminderCalls[0].(*foundryv1.StopFoundryRemindersRequest)
		assert.Equal(t, sendtoken.Hash(siteSecret), got.GetSecretSha256())
		assert.Equal(t, "ada@example.com", got.GetEmail())
	})
	t.Run("only takes POST", func(t *testing.T) {
		d := newDoor(t, nil)
		for _, path := range []string{remindPath, stopPath} {
			r := remind(path, remindBody)
			r.Method = http.MethodGet
			assert.Equal(t, http.StatusMethodNotAllowed, d.do(r).Code, path)
		}
		assert.Equal(t, http.StatusNotFound, d.do(remind("/v1/reminders/start", remindBody)).Code)
		assert.Zero(t, d.backend.reminderCount())
	})
}

// What isn't the site's request is refused before the backend.
func TestReminderRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		request func() *http.Request
		status  int
		code    string
	}{
		"no bearer": {func() *http.Request {
			r := remind(remindPath, remindBody)
			r.Header.Del("Authorization")
			return r
		}, http.StatusUnauthorized, codeUnauthorized},
		"another scheme": {func() *http.Request {
			r := remind(remindPath, remindBody)
			r.Header.Set("Authorization", "Basic "+siteSecret)
			return r
		}, http.StatusUnauthorized, codeUnauthorized},
		"a bearer not of the secret's form": {func() *http.Request {
			r := remind(remindPath, remindBody)
			r.Header.Set("Authorization", "Bearer hunter2")
			return r
		}, http.StatusUnauthorized, codeUnauthorized},
		"a send token": {func() *http.Request {
			r := remind(remindPath, remindBody)
			r.Header.Set("Authorization", "Bearer "+liveToken)
			return r
		}, http.StatusUnauthorized, codeUnauthorized},
		"not JSON": {func() *http.Request {
			r := remind(remindPath, remindBody)
			r.Header.Set("Content-Type", "text/plain")
			return r
		}, http.StatusUnsupportedMediaType, codeUnsupportedMediaType},
		"a Content-Length past the cap": {func() *http.Request {
			r := remind(remindPath, remindBody)
			r.ContentLength = maxReminderBody + 1
			return r
		}, http.StatusRequestEntityTooLarge, codePayloadTooLarge},
		"a body past the cap": {func() *http.Request {
			r := remind(remindPath, `{"email":"`+strings.Repeat("a", maxReminderBody)+`@example.com"}`)
			r.ContentLength = -1
			return r
		}, http.StatusRequestEntityTooLarge, codePayloadTooLarge},
		"an empty body": {func() *http.Request { return remind(remindPath, "") }, http.StatusBadRequest, codeInvalidArguments},
		"an unknown field": {func() *http.Request {
			return remind(remindPath, `{"email":"a@b.co","consent":"remind-v1","name":"Ada"}`)
		}, http.StatusBadRequest, codeInvalidArguments},
		"two values":        {func() *http.Request { return remind(remindPath, remindBody+remindBody) }, http.StatusBadRequest, codeInvalidArguments},
		"no address":        {func() *http.Request { return remind(remindPath, `{"time_zone":"UTC","consent":"remind-v1"}`) }, http.StatusBadRequest, codeInvalidArguments},
		"no consent":        {func() *http.Request { return remind(remindPath, `{"email":"ada@example.com","time_zone":"UTC"}`) }, http.StatusBadRequest, codeInvalidArguments},
		"a stop of no one":  {func() *http.Request { return remind(stopPath, `{"email":" "}`) }, http.StatusBadRequest, codeInvalidArguments},
		"a stop's own body": {func() *http.Request { return remind(stopPath, remindBody) }, http.StatusBadRequest, codeInvalidArguments},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDoor(t, nil)
			refusal := requireRefused(t, d.do(c.request()), c.status, c.code)
			assert.NotContains(t, refusal.Message, "ada@", "a refusal quotes no address")
			assert.Zero(t, d.backend.reminderCount())
		})
	}
}

// The backend's refusals are mapped to what the site can act on.
func TestReminderBackendAnswers(t *testing.T) {
	limited, _ := status.New(codes.ResourceExhausted, "Foundry is taking too many reminders just now; ask again later").
		WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(15 * time.Minute)})
	for name, c := range map[string]struct {
		err        error
		status     int
		code       string
		retryAfter string
	}{
		"an address it can't take": {status.Error(codes.InvalidArgument, "email must be one address"), http.StatusBadRequest, codeInvalidArguments, ""},
		"another secret":           {status.Error(codes.Unauthenticated, "no"), http.StatusUnauthorized, codeUnauthorized, ""},
		"another caller":           {status.Error(codes.PermissionDenied, "no"), http.StatusUnauthorized, codeUnauthorized, ""},
		"reminders off":            {status.Error(codes.FailedPrecondition, "off"), http.StatusNotFound, codeNotFound, ""},
		"past the hour's cap":      {limited.Err(), http.StatusTooManyRequests, codeRateLimited, "900"},
		"past a cap with no wait":  {status.Error(codes.ResourceExhausted, "busy"), http.StatusTooManyRequests, codeRateLimited, "60"},
		"a backend away":           {status.Error(codes.Unavailable, "connection refused"), http.StatusServiceUnavailable, codeBackendUnavailable, "1"},
		"a backend failing":        {status.Error(codes.Internal, "boom"), http.StatusInternalServerError, codeInternal, ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDoor(t, nil)
			d.backend.reminderErr = c.err
			for _, path := range []string{remindPath, stopPath} {
				body := remindBody
				if path == stopPath {
					body = `{"email":"ada@example.com"}`
				}
				rec := d.do(remind(path, body))
				refusal := requireRefused(t, rec, c.status, c.code)
				assert.Equal(t, c.retryAfter, rec.Header().Get("Retry-After"), path)
				if c.code == codeInvalidArguments {
					assert.Equal(t, "email must be one address", refusal.Message, "the backend's words")
				}
				if c.code == codeUnauthorized {
					assert.NotEmpty(t, rec.Header().Get("WWW-Authenticate"))
				}
			}
		})
	}
}

// guess is a bearer of the secret's form that isn't the site's.
const guess = "0000000000000000000000000000000000000000000000000000000000000000"

// guessing is a request of the site's to path, bearing guess.
func guessing(path, body string) *http.Request {
	r := remind(path, body)
	r.Header.Set("Authorization", "Bearer "+guess)
	return r
}

// Until the backend has taken the site's secret, the reminders have their
// address's bucket, as each source's sends from it have theirs, all within
// the address's ten times one, so one address can't flood either. Once it
// has, the site's requests skip it: the site calls from a cloud's shared
// addresses, which anyone's requests may hold.
func TestReminderAddressBucket(t *testing.T) {
	d := newDoor(t, func(c *config.EventsConfig) { c.Endpoint.AddressBurstRequests = 2 })
	// Bearers of the secret's form the pod hasn't seen taken (the fake backend takes any, and
	// the pod trusts the one it took last).
	untrusted := func(digit string) *http.Request {
		r := remind(remindPath, remindBody)
		r.Header.Set("Authorization", "Bearer "+strings.Repeat(digit, 64))
		return r
	}
	require.Equal(t, http.StatusOK, d.do(untrusted("1")).Code)
	require.Equal(t, http.StatusOK, d.do(remind(remindPath, remindBody)).Code, "the address's second request")
	requireRefused(t, d.do(untrusted("2")), http.StatusTooManyRequests, codeRateLimited)
	for range 2 {
		require.Equal(t, http.StatusOK, d.do(post(validBody)).Code, "the source's own bucket")
	}
	requireRefused(t, d.do(post(validBody)), http.StatusTooManyRequests, codeRateLimited)
	assert.Equal(t, 2, d.backend.reminderCount())
	for range 3 {
		require.Equal(t, http.StatusOK, d.do(remind(remindPath, remindBody)).Code, "the site's secret, taken, skips the bucket")
	}
}

// Bearers that aren't the site's secret spend the address's failures,
// sendtoken.FailuresPerMinute a minute: those of another form before the
// pod's room or the backend, those the backend refuses after it. With none
// left, the address's requests are refused before either, the site's
// secret too until the pod has seen it taken.
func TestReminderFailedBearers(t *testing.T) {
	t.Run("of another form", func(t *testing.T) {
		d := newDoor(t, nil)
		for range sendtoken.FailuresPerMinute {
			r := remind(remindPath, remindBody)
			r.Header.Set("Authorization", "Bearer hunter2")
			requireRefused(t, d.do(r), http.StatusUnauthorized, codeUnauthorized)
		}
		requireRefused(t, d.do(guessing(remindPath, remindBody)), http.StatusTooManyRequests, codeRateLimited)
		requireRefused(t, d.do(remind(remindPath, remindBody)), http.StatusTooManyRequests, codeRateLimited)
		assert.Zero(t, d.backend.reminderCount())
		d.clock.advance(6 * time.Second)
		require.Equal(t, http.StatusOK, d.do(remind(remindPath, remindBody)).Code, "a failure comes back every 6 s")
	})
	t.Run("the backend refused", func(t *testing.T) {
		d := newDoor(t, nil)
		d.backend.reminderErr = status.Error(codes.Unauthenticated, "the bearer is not the site's reminders secret")
		for range sendtoken.FailuresPerMinute {
			requireRefused(t, d.do(guessing(remindPath, remindBody)), http.StatusUnauthorized, codeUnauthorized)
		}
		requireRefused(t, d.do(guessing(remindPath, remindBody)), http.StatusTooManyRequests, codeRateLimited)
		assert.Equal(t, sendtoken.FailuresPerMinute, d.backend.reminderCount(), "the last never reached it")
		other := guessing(remindPath, remindBody)
		other.Header.Set("X-Forwarded-For", elsewhere)
		requireRefused(t, d.do(other), http.StatusUnauthorized, codeUnauthorized)
	})
	// The pod forgets a secret the backend no longer takes, so its requests
	// are the address's again: here its bucket of one, spent by the first.
	t.Run("a secret taken, then changed", func(t *testing.T) {
		d := newDoor(t, func(c *config.EventsConfig) { c.Endpoint.AddressBurstRequests = 1 })
		require.Equal(t, http.StatusOK, d.do(remind(remindPath, remindBody)).Code)
		d.backend.reminderErr = status.Error(codes.Unauthenticated, "the bearer is not the site's reminders secret")
		requireRefused(t, d.do(remind(remindPath, remindBody)), http.StatusUnauthorized, codeUnauthorized)
		requireRefused(t, d.do(remind(remindPath, remindBody)), http.StatusTooManyRequests, codeRateLimited)
	})
}

// Until its secret is taken, one address holds at most
// address_max_in_flight of the pod's places, as its sends do, however
// slowly its bodies arrive; the site's secret, taken, holds only the pod's.
func TestReminderAddressPlaces(t *testing.T) {
	d := newDoor(t, func(c *config.EventsConfig) { c.Endpoint.AddressMaxInFlight = 1 })
	leave, ok := d.h.gate.addressPlace(address)
	require.True(t, ok)
	requireRefused(t, d.do(remind(remindPath, remindBody)), http.StatusTooManyRequests, codeRateLimited)
	assert.Zero(t, d.backend.reminderCount())
	leave()
	require.Equal(t, http.StatusOK, d.do(remind(remindPath, remindBody)).Code)
	leave, ok = d.h.gate.addressPlace(address)
	require.True(t, ok)
	defer leave()
	require.Equal(t, http.StatusOK, d.do(remind(remindPath, remindBody)).Code, "the site's secret, taken")
}

// A request's log line names its route, status and code, never the address,
// zone or bearer, whatever it ended as; each answer is counted.
func TestReminderLog(t *testing.T) {
	var logs bytes.Buffer
	cfg := config.Defaults().Foundry.Events
	backend := &fakeBackend{live: map[string]sendtoken.Sender{}}
	clock := &clock{at: t0}
	h := newHandler(dial(t, backend), cfg, config.SlackConfig{}, slog.New(slog.NewJSONHandler(&logs, nil)), clock.now)
	routes := h.routes()
	do := func(r *http.Request) int {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, r)
		return rec.Code
	}
	require.Equal(t, http.StatusOK, do(remind(remindPath, remindBody)))
	backend.reminderErr = status.Error(codes.Unavailable, "dial tcp: connection refused")
	require.Equal(t, http.StatusServiceUnavailable, do(remind(stopPath, `{"email":"ada@example.com"}`)))
	require.Equal(t, http.StatusBadRequest, do(remind(remindPath, `{"email":"ada@example.com","consent":"remind-v1","x":1}`)))

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	require.Len(t, lines, 3)
	for _, line := range lines {
		// The address's local part and domain, not "ada" alone: a request
		// id is a random UUID, whose hex can hold "ada".
		assert.NotContains(t, line, "ada@", "the address")
		assert.NotContains(t, line, "example.com", "the address")
		assert.NotContains(t, line, "London", "the zone")
		assert.NotContains(t, line, siteSecret, "the bearer")
		var entry map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		assert.Equal(t, "foundry reminders request", entry["msg"])
		assert.Contains(t, []any{"create", "stop"}, entry["route"])
	}
	assert.Contains(t, lines[1], "connection refused", "a 5xx logs the backend's error")
}
