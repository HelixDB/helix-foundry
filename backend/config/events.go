package config

import (
	"fmt"
	"math"
	"time"
)

// EventsEndpointConfig is the foundry-events role: the HTTP door that
// takes API sources' pieces, POST /v1/sources/{id}/pieces with a send token
// as the bearer, and forwards them to the backend's SendFoundryEvents. It
// first runs the backend's stateless rules under foundry.events' piece
// limits, so a send they refuse never reaches the backend. It holds no
// secret and stores nothing.
//
// A request passes, cheapest first: the address's bucket, the wire caps
// (MaxBodyBytes), the pod's bucket and its in-flight bounds, then the send
// token, looked up again past ValidatedFor. Its bounds are checked only
// where the role runs (Validate); PublicURL wherever the config loads, since
// the MCP reads it.
//
// Slack's routes (foundry.slack) pass a gate of their own, Slack, so a flood
// of either never refuses the other.
type EventsEndpointConfig struct {
	// GRPC and HTTP are the role's listeners; HTTP takes the pieces.
	GRPC ServiceGRPCConfig `koanf:"grpc"`
	HTTP ServiceHTTPConfig `koanf:"http"`
	// Backend is the backend the door forwards each send to.
	Backend BackendClientConfig `koanf:"backend"`
	// PublicURL is the door's origin, such as https://ingest.helix-db.com,
	// which the MCP gives senders. Empty means the deployment has no HTTP door.
	PublicURL string `koanf:"public_url"`
	// MaxBodyBytes caps a request's body on the wire. Its data may be
	// pretty-printed, so it is above max_send_bytes, which the door checks on
	// the data compacted.
	MaxBodyBytes int64 `koanf:"max_body_bytes"`
	// AddressRequestsPerSecond and AddressBurstRequests bound each client's
	// requests on a pod: for the sends, an address and the API source it
	// sends to, so the senders sharing an address (Clay's customers) never
	// spend each other's; an address has ten times them across its sources.
	// They sit above one workspace's send rate, so they never bind a single
	// source.
	AddressRequestsPerSecond int `koanf:"address_requests_per_second"`
	AddressBurstRequests     int `koanf:"address_burst_requests"`
	// AddressMaxInFlight is how many requests one client (for the sends, an
	// address and its source) may have in flight on a pod, its bodies' bytes
	// included, held until each is answered; an address has twice it across
	// its sources, within the bounds below. It stays below MaxInFlight, and
	// its bodies at most MaxBodyBytes each below MaxBytesInFlight, so one
	// address, slow bodies and all, never holds all of a pod's room.
	AddressMaxInFlight int `koanf:"address_max_in_flight"`
	// RequestsPerSecond and BurstRequests bound a pod's requests.
	RequestsPerSecond int `koanf:"requests_per_second"`
	BurstRequests     int `koanf:"burst_requests"`
	// MaxInFlight is how many requests a pod serves at once, and
	// MaxBytesInFlight how many bytes of their bodies it holds, a body of
	// unknown length weighing MaxBodyBytes. A request past either is refused,
	// never queued.
	MaxInFlight      int   `koanf:"max_in_flight"`
	MaxBytesInFlight int64 `koanf:"max_bytes_in_flight"`
	// ValidatedFor is how long a pod admits a send token it found live
	// without looking it up again. The backend reads the token again on every
	// send, so a revoked token's sends are refused at once all the same.
	ValidatedFor time.Duration `koanf:"validated_for"`
	// Slack is the gate of Slack's routes, its bodies capped at
	// SlackEventsBodyBytes and SlackInteractivityBodyBytes. Slack sends from
	// few addresses, so its address bounds are wide.
	Slack DoorGateConfig `koanf:"slack"`
	// SlackFeed and SlackReply are the gates of Slack's channel messages
	// (slack.ClassFeed) and of replies in threads (slack.ClassReply), each
	// held until the backend answers, so a flood of a channel's messages
	// never refuses a mention, a click or a reply to the bot. Only events
	// are sorted into them, so their bodies are capped at
	// SlackEventsBodyBytes.
	SlackFeed  DoorGateConfig `koanf:"slack_feed"`
	SlackReply DoorGateConfig `koanf:"slack_reply"`
	// Relay is the gate of the Slack relay's calls from linked installs
	// (foundry.slack.relay), apart from Slack's and the sends', its bodies
	// capped at MaxSlackRelayCallBytes. A claim, which waits up to
	// claim_wait, holds one of RelayMaxWaiting places instead, and a link
	// has one claim waiting per pod.
	Relay           DoorGateConfig `koanf:"relay"`
	RelayMaxWaiting int            `koanf:"relay_max_waiting"`
}

// DoorGateConfig is one gate of the foundry-events door: what a pod admits
// of one class of its routes, apart from the others'. A request is charged
// to its address's bucket, then takes one of its address's places in
// flight, then the pod's place, its body's bytes and the pod's bucket; past
// any bound it is refused, never queued.
type DoorGateConfig struct {
	// AddressRequestsPerSecond and AddressBurstRequests bound each client
	// address's requests on a pod.
	AddressRequestsPerSecond int `koanf:"address_requests_per_second"`
	AddressBurstRequests     int `koanf:"address_burst_requests"`
	// AddressMaxInFlight is how many requests one client address may have
	// in flight on a pod, held until each is answered: below MaxInFlight,
	// and that many of the largest bodies below MaxBytesInFlight, so one
	// address never holds all of a pod's room.
	AddressMaxInFlight int `koanf:"address_max_in_flight"`
	// RequestsPerSecond and BurstRequests bound a pod's requests.
	RequestsPerSecond int `koanf:"requests_per_second"`
	BurstRequests     int `koanf:"burst_requests"`
	// MaxInFlight is how many requests a pod serves at once, and
	// MaxBytesInFlight how many bytes of their bodies it holds, a body of
	// unknown length weighing the largest a body may be.
	MaxInFlight      int   `koanf:"max_in_flight"`
	MaxBytesInFlight int64 `koanf:"max_bytes_in_flight"`
}

// SendGate is the gate of the door's sends and reminders: the endpoint's
// own bounds, its bodies capped at MaxBodyBytes.
func (d EventsEndpointConfig) SendGate() DoorGateConfig {
	return DoorGateConfig{
		AddressRequestsPerSecond: d.AddressRequestsPerSecond, AddressBurstRequests: d.AddressBurstRequests, AddressMaxInFlight: d.AddressMaxInFlight,
		RequestsPerSecond: d.RequestsPerSecond, BurstRequests: d.BurstRequests, MaxInFlight: d.MaxInFlight, MaxBytesInFlight: d.MaxBytesInFlight,
	}
}

// validate checks g, named by prefix, for bodies of at most maxBody bytes.
func (g DoorGateConfig) validate(prefix string, maxBody int64) error {
	for _, v := range []struct {
		name  string
		value int64
	}{
		{"address_requests_per_second", int64(g.AddressRequestsPerSecond)}, {"address_burst_requests", int64(g.AddressBurstRequests)},
		{"address_max_in_flight", int64(g.AddressMaxInFlight)},
		{"requests_per_second", int64(g.RequestsPerSecond)}, {"burst_requests", int64(g.BurstRequests)},
		{"max_in_flight", int64(g.MaxInFlight)}, {"max_bytes_in_flight", g.MaxBytesInFlight},
	} {
		if v.value <= 0 {
			return fmt.Errorf("%s.%s must be positive", prefix, v.name)
		}
	}
	switch {
	case g.MaxBytesInFlight < maxBody:
		return fmt.Errorf("%s.max_bytes_in_flight must be at least max_body_bytes, or the largest body is always refused", prefix)
	case g.AddressMaxInFlight >= g.MaxInFlight || int64(g.AddressMaxInFlight)*maxBody >= g.MaxBytesInFlight:
		return fmt.Errorf("%s.address_max_in_flight is %d; it must be below max_in_flight (%d), and that many bodies of max_body_bytes below max_bytes_in_flight (%d), so one address never holds all of a pod's room",
			prefix, g.AddressMaxInFlight, g.MaxInFlight, g.MaxBytesInFlight)
	}
	return nil
}

// EventEnvelopeBytes is the least room foundry.events.endpoint.max_body_bytes
// leaves a body beyond foundry.events.max_send_bytes: for its pieces' ids and
// times, its client_token and its JSON's punctuation.
const EventEnvelopeBytes = 128 << 10

// MaxEventValidatedFor bounds foundry.events.endpoint.validated_for: a token
// revoked meanwhile still reaches the backend, which refuses it, for as long.
const MaxEventValidatedFor = 5 * time.Minute

// Validate checks the door's bounds where the foundry-events role runs.
// sendBytes is foundry.events.max_send_bytes, a send's compacted data, which
// a body must hold with its envelope; a body stays within MaxEventSendBytes,
// as the request the door forwards it in does. Its Slack gates are checked
// whether or not foundry.slack is on.
func (d EventsEndpointConfig) Validate(sendBytes int) error {
	switch least := int64(sendBytes) + EventEnvelopeBytes; {
	case d.GRPC.Listen == "" || d.HTTP.Listen == "":
		return fmt.Errorf("foundry.events.endpoint grpc.listen and http.listen must be set when 'foundry-events' is in services")
	case d.Backend.Address == "":
		return fmt.Errorf("foundry.events.endpoint.backend.address must be set when 'foundry-events' is in services")
	case d.MaxBodyBytes < least || d.MaxBodyBytes > MaxEventSendBytes:
		return fmt.Errorf("foundry.events.endpoint.max_body_bytes is %d; it must be from foundry.events.max_send_bytes plus %d (%d) to %d",
			d.MaxBodyBytes, EventEnvelopeBytes, least, MaxEventSendBytes)
	case d.ValidatedFor <= 0 || d.ValidatedFor > MaxEventValidatedFor:
		return fmt.Errorf("foundry.events.endpoint.validated_for is %s; it must be above 0 and at most %s", d.ValidatedFor, MaxEventValidatedFor)
	}
	if err := d.SendGate().validate("foundry.events.endpoint", d.MaxBodyBytes); err != nil {
		return err
	}
	if err := d.Slack.validate("foundry.events.endpoint.slack", max(SlackEventsBodyBytes, SlackInteractivityBodyBytes)); err != nil {
		return err
	}
	if err := d.SlackFeed.validate("foundry.events.endpoint.slack_feed", SlackEventsBodyBytes); err != nil {
		return err
	}
	if err := d.SlackReply.validate("foundry.events.endpoint.slack_reply", SlackEventsBodyBytes); err != nil {
		return err
	}
	if d.RelayMaxWaiting < 1 {
		return fmt.Errorf("foundry.events.endpoint.relay_max_waiting must be positive")
	}
	return d.Relay.validate("foundry.events.endpoint.relay", MaxSlackRelayCallBytes)
}

// EventsConfig drives event sources (connector kind events), which
// people and their agents send pieces of JSON to. Every plan has the same.
type EventsConfig struct {
	// Endpoint is the foundry-events role, the HTTP door to event sources
	// beside the MCP's send tool.
	Endpoint EventsEndpointConfig `koanf:"endpoint"`
	// MaxSourcesPerWorkspace is how many live event sources a workspace may
	// have, and MaxTokensPerSource how many live send tokens a source may.
	MaxSourcesPerWorkspace int `koanf:"max_sources_per_workspace"`
	MaxTokensPerSource     int `koanf:"max_tokens_per_source"`
	// MaxPiecesPerSend, MaxSendBytes and MaxPieceBytes bound one send: its
	// pieces, the compacted data of them all, and that of one.
	MaxPiecesPerSend int `koanf:"max_pieces_per_send"`
	MaxSendBytes     int `koanf:"max_send_bytes"`
	MaxPieceBytes    int `koanf:"max_piece_bytes"`
	// MaxFields is how many top-level fields a source's pieces may carry.
	MaxFields int `koanf:"max_fields"`
	// The send rates, a sustained rate and a burst, per source and per
	// workspace.
	SourceSendsPerSecond    int `koanf:"source_sends_per_second"`
	SourceSendsBurst        int `koanf:"source_sends_burst"`
	WorkspaceSendsPerSecond int `koanf:"workspace_sends_per_second"`
	WorkspaceSendsBurst     int `koanf:"workspace_sends_burst"`
	// WorkspacePiecesPerDay and WorkspaceBytesPerDay cap what a workspace
	// sends in a UTC day: its pieces, and their compacted data.
	WorkspacePiecesPerDay int64 `koanf:"workspace_pieces_per_day"`
	WorkspaceBytesPerDay  int64 `koanf:"workspace_bytes_per_day"`
	// SendConcurrency is how many send transactions the backend runs at
	// once, across the deployment: each holds one of the pool's connections.
	SendConcurrency int `koanf:"send_concurrency"`
	// MaxSendsInProgress is how many sends the backend checks, encodes and
	// stores at once, across the deployment, before their transactions: each holds its
	// pieces several times over in memory meanwhile, and a send past it waits.
	MaxSendsInProgress int `koanf:"max_sends_in_progress"`
	// SyncAfter is how long after a send its source syncs, and the least
	// time between two of its syncs; SyncAfterPerMillionRows adds this much
	// per million rows of its table, since every merge rewrites it.
	SyncAfter               time.Duration `koanf:"sync_after"`
	SyncAfterPerMillionRows time.Duration `koanf:"sync_after_per_million_rows"`
	// MaxBatchesPerSync, MaxPiecesPerSync and MaxBytesPerSync bound one
	// sync's read of a source (events.ReadBudget). The bytes are estimated:
	// a batch's, plus each piece's padding and parsed fields.
	MaxBatchesPerSync int   `koanf:"max_batches_per_sync"`
	MaxPiecesPerSync  int64 `koanf:"max_pieces_per_sync"`
	MaxBytesPerSync   int64 `koanf:"max_bytes_per_sync"`
	// MaxExtracted is how many pieces a source's own document set holds, the
	// newest received, at every commit; at most
	// foundry.documents.max_per_stream.
	MaxExtracted int `koanf:"max_extracted"`
	// MaxSystemUSDPerSourceMonth is what work no person started may spend
	// extracting one source's pieces in a UTC month, and
	// MaxSystemUSDPerWorkspaceMonth what it may spend on all of a
	// workspace's sources together (Foundry.SetAllowances).
	MaxSystemUSDPerSourceMonth    float64 `koanf:"max_system_usd_per_source_month"`
	MaxSystemUSDPerWorkspaceMonth float64 `koanf:"max_system_usd_per_workspace_month"`
}

// MaxEventSendBytes bounds foundry.events.max_send_bytes: a send is held
// whole while it is checked, encoded and stored, and travels in one gRPC
// request, so it stays within gRPC's default 4 MiB message.
const MaxEventSendBytes = 4 << 20

// MinEventBytesPerSync bounds foundry.events.max_bytes_per_sync from below:
// a sync's read always takes its first batch, so its budget must hold
// several of the largest sends.
const MinEventBytesPerSync = 8 << 20

func (e EventsConfig) Validate() error {
	for _, v := range []struct {
		name  string
		value int64
	}{
		{"max_sources_per_workspace", int64(e.MaxSourcesPerWorkspace)}, {"max_tokens_per_source", int64(e.MaxTokensPerSource)},
		{"max_pieces_per_send", int64(e.MaxPiecesPerSend)}, {"max_send_bytes", int64(e.MaxSendBytes)},
		{"max_piece_bytes", int64(e.MaxPieceBytes)}, {"max_fields", int64(e.MaxFields)},
		{"source_sends_per_second", int64(e.SourceSendsPerSecond)}, {"source_sends_burst", int64(e.SourceSendsBurst)},
		{"workspace_sends_per_second", int64(e.WorkspaceSendsPerSecond)}, {"workspace_sends_burst", int64(e.WorkspaceSendsBurst)},
		{"workspace_pieces_per_day", e.WorkspacePiecesPerDay}, {"workspace_bytes_per_day", e.WorkspaceBytesPerDay},
		{"send_concurrency", int64(e.SendConcurrency)}, {"sync_after", int64(e.SyncAfter)},
		{"max_sends_in_progress", int64(e.MaxSendsInProgress)},
		{"sync_after_per_million_rows", int64(e.SyncAfterPerMillionRows)},
		{"max_batches_per_sync", int64(e.MaxBatchesPerSync)}, {"max_pieces_per_sync", e.MaxPiecesPerSync},
		{"max_bytes_per_sync", e.MaxBytesPerSync}, {"max_extracted", int64(e.MaxExtracted)},
	} {
		if v.value <= 0 {
			return fmt.Errorf("foundry.events.%s must be positive", v.name)
		}
	}
	for _, v := range []struct {
		name string
		usd  float64
	}{
		{"max_system_usd_per_source_month", e.MaxSystemUSDPerSourceMonth},
		{"max_system_usd_per_workspace_month", e.MaxSystemUSDPerWorkspaceMonth},
	} {
		// Spend is counted in whole millionths of a dollar (SetAllowances),
		// so the amount must round to at least one and fit an int64: this
		// also refuses NaN and the infinities.
		if micros := math.Round(v.usd * 1e6); !(micros >= 1 && micros < math.MaxInt64) {
			return fmt.Errorf("foundry.events.%s must be positive: at least a millionth of a dollar", v.name)
		}
	}
	switch {
	case e.MaxPieceBytes > e.MaxSendBytes || e.MaxSendBytes > MaxEventSendBytes:
		return fmt.Errorf("foundry.events max_piece_bytes must be at most max_send_bytes, and max_send_bytes at most %d", MaxEventSendBytes)
	case e.MaxBytesPerSync < MinEventBytesPerSync:
		return fmt.Errorf("foundry.events.max_bytes_per_sync must be at least %d", MinEventBytesPerSync)
	}
	// The MCP joins send URLs onto the door's origin in whatever role reads
	// it, so it is checked wherever the config loads.
	public := e.Endpoint.PublicURL
	if public == "" {
		return nil
	}
	origin, err := validatedApplicationOrigin(public)
	switch {
	case err != nil:
		return fmt.Errorf("foundry.events.endpoint.public_url: %w", err)
	case origin != public:
		return fmt.Errorf("foundry.events.endpoint.public_url %q must be an origin, such as https://ingest.helix-db.com, with no path", public)
	}
	return nil
}
