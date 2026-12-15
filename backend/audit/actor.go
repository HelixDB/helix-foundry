package audit

import (
	"errors"
	"fmt"
)

// ActorKind is who made a change. Its key is stored.
type ActorKind uint8

// The actor kinds. ActorKindUnspecified is none.
const (
	ActorKindUnspecified ActorKind = iota
	// ActorKindUser is a person (User).
	ActorKindUser
	// ActorKindAgentKey is a workspace agent key, a service credential
	// (AgentKey).
	ActorKindAgentKey
	// ActorKindAutomation is an automation's run, for its owner (Automation).
	ActorKindAutomation
	// ActorKindSystem is a Foundry worker on its own (System).
	ActorKindSystem
	actorKindCount
)

var actorKindKeys = [...]string{
	ActorKindUnspecified: "",
	ActorKindUser:        "user",
	ActorKindAgentKey:    "agent_key",
	ActorKindAutomation:  "automation",
	ActorKindSystem:      "system",
}

// Every actor kind has a key: the table is as long as the set.
var _ = [1]struct{}{}[len(actorKindKeys)-int(actorKindCount)]

// Key is the kind's stored key; "" for ActorKindUnspecified or a value
// outside the set.
func (k ActorKind) Key() string { return keyOf(actorKindKeys[:], k) }

// Valid reports whether k is one of the set's kinds.
func (k ActorKind) Valid() bool { return k > ActorKindUnspecified && k < actorKindCount }

// ParseActorKind is the kind key names; ActorKindUnspecified for a key this
// release doesn't know.
func ParseActorKind(key string) ActorKind { return parseKey[ActorKind](actorKindKeys[:], key) }

// ActorKinds is every actor kind, in order.
func ActorKinds() []ActorKind { return members[ActorKind](actorKindCount) }

// Source is how a change reached Foundry. Each actor kind has its own
// sources (UserSource, KeySource; an automation's is SourceAutomation, a
// system actor's SourceWorker), which the table's CHECK pins. Its key is
// stored.
type Source uint8

// The sources. SourceUnspecified is none.
const (
	SourceUnspecified Source = iota
	// SourceApp is the Foundry site, or a direct call with a user's session.
	SourceApp
	// SourceMCP is an agent through the Helix MCP (or a local install's).
	SourceMCP
	// SourceFounder is a Founder turn on the site.
	SourceFounder
	// SourceSlack is Founder in Slack.
	SourceSlack
	// SourceAPI is an agent key's own API calls: a partner app, Zapier or
	// an agent's key.
	SourceAPI
	// SourceAutomation is an automation's run.
	SourceAutomation
	// SourceWorker is a Foundry worker.
	SourceWorker
	sourceCount
)

var sourceKeys = [...]string{
	SourceUnspecified: "",
	SourceApp:         "app",
	SourceMCP:         "mcp",
	SourceFounder:     "founder",
	SourceSlack:       "slack",
	SourceAPI:         "api",
	SourceAutomation:  "automation",
	SourceWorker:      "worker",
}

// Every source has a key: the table is as long as the set.
var _ = [1]struct{}{}[len(sourceKeys)-int(sourceCount)]

// Key is the source's stored key; "" for SourceUnspecified or a value
// outside the set.
func (s Source) Key() string { return keyOf(sourceKeys[:], s) }

// Valid reports whether s is one of the set's sources.
func (s Source) Valid() bool { return s > SourceUnspecified && s < sourceCount }

// ParseSource is the source key names; SourceUnspecified for a key this
// release doesn't know.
func ParseSource(key string) Source { return parseKey[Source](sourceKeys[:], key) }

// Sources is every source, in order.
func Sources() []Source { return members[Source](sourceCount) }

// UserSource is how a person's change reached Foundry: the Sources a User
// may have.
type UserSource Source

// The sources of a person's change.
const (
	UserApp     = UserSource(SourceApp)
	UserMCP     = UserSource(SourceMCP)
	UserFounder = UserSource(SourceFounder)
	UserSlack   = UserSource(SourceSlack)
)

// Valid reports whether s is one of a person's sources.
func (s UserSource) Valid() bool {
	switch s {
	case UserApp, UserMCP, UserFounder, UserSlack:
		return true
	}
	return false
}

// KeySource is how an agent key's change reached Foundry: the Sources an
// AgentKey may have.
type KeySource Source

// The sources of an agent key's change.
const (
	KeyMCP     = KeySource(SourceMCP)
	KeyAPI     = KeySource(SourceAPI)
	KeyFounder = KeySource(SourceFounder)
	KeySlack   = KeySource(SourceSlack)
)

// Valid reports whether s is one of an agent key's sources.
func (s KeySource) Valid() bool {
	switch s {
	case KeyMCP, KeyAPI, KeyFounder, KeySlack:
		return true
	}
	return false
}

// Worker is the Foundry worker a system event's change was made by. Its key
// is the system actor's stored id.
type Worker uint8

// The workers. WorkerUnspecified is none: a key this release doesn't know.
const (
	WorkerUnspecified Worker = iota
	// WorkerScheduler queues connectors' scheduled syncs.
	WorkerScheduler
	// WorkerAccounts watches connectors' sign-ins.
	WorkerAccounts
	// WorkerGraph runs loads, extracts and their retention.
	WorkerGraph
	// WorkerOntology runs generations and refreshes.
	WorkerOntology
	// WorkerAutomations triggers and pauses automations.
	WorkerAutomations
	// WorkerSlack follows Slack's installs.
	WorkerSlack
	// WorkerAgentHosts pairs Founder helpers.
	WorkerAgentHosts
	workerCount
)

var workerKeys = [...]string{
	WorkerUnspecified: "",
	WorkerScheduler:   "scheduler",
	WorkerAccounts:    "accounts",
	WorkerGraph:       "graph",
	WorkerOntology:    "ontology",
	WorkerAutomations: "automations",
	WorkerSlack:       "slack",
	WorkerAgentHosts:  "agent_hosts",
}

// workerLabels are the workers in English, as the site shows a system
// actor ("System · Founder helpers"), which free-text search matches.
var workerLabels = [...]string{
	WorkerUnspecified: "",
	WorkerScheduler:   "Scheduler",
	WorkerAccounts:    "Accounts",
	WorkerGraph:       "Graph",
	WorkerOntology:    "Ontology",
	WorkerAutomations: "Automations",
	WorkerSlack:       "Slack",
	WorkerAgentHosts:  "Founder helpers",
}

// Every worker has a key and a label: the tables are as long as the set.
var (
	_ = [1]struct{}{}[len(workerKeys)-int(workerCount)]
	_ = [1]struct{}{}[len(workerLabels)-int(workerCount)]
)

// Key is the worker's stored key; "" for WorkerUnspecified or a value
// outside the set.
func (w Worker) Key() string { return keyOf(workerKeys[:], w) }

// Valid reports whether w is one of the set's workers.
func (w Worker) Valid() bool { return w > WorkerUnspecified && w < workerCount }

// ParseWorker is the worker key names; WorkerUnspecified for a key this
// release doesn't know.
func ParseWorker(key string) Worker { return parseKey[Worker](workerKeys[:], key) }

// Workers is every worker, in order.
func Workers() []Worker { return members[Worker](workerCount) }

// Label is the worker in English ("Founder helpers"); "" for
// WorkerUnspecified or a value outside the set.
func (w Worker) Label() string { return keyOf(workerLabels[:], w) }

// MatchWorkers is every worker whose key, with spaces for its underscores,
// or English label contains text, ignoring case: what free-text search
// matches system actors by. None for blank text.
func MatchWorkers(text string) []Worker {
	return matchLabels(Workers(), Worker.Key, Worker.Label, text)
}

// Actor is who made a change: exactly one of User, AgentKey, Automation and
// System. It is sealed, and Columns is the only way to its stored kind and
// source, so a row can't pair a kind with a source the table's CHECK
// refuses.
type Actor interface{ actor() }

// User is a person, by user id.
type User struct {
	ID     string
	Source UserSource
}

// AgentKey is a workspace agent key (a service credential), by its id.
type AgentKey struct {
	ID     string
	Source KeySource
}

// Automation is a step of an automation's run, made for its owner.
type Automation struct {
	ID          string
	RunID       string
	OwnerUserID string
}

// System is a Foundry worker's change on its own, for the person who asked
// for the job (OnBehalfOf), if anyone did.
type System struct {
	Worker     Worker
	OnBehalfOf string
}

func (User) actor()       {}
func (AgentKey) actor()   {}
func (Automation) actor() {}
func (System) actor()     {}

// Column widths of the stored actor.
const (
	maxActorIDBytes = 64
	maxRunIDBytes   = 26
)

// errNoActor is a nil Actor.
var errNoActor = errors.New("audit: an event needs an actor")

// Columns is a's stored kind, id and source, with its on-behalf-of user and
// automation run (nil where it has none). It panics on a nil Actor: an
// event's is checked first (Event.Validate).
func Columns(a Actor) (kind ActorKind, id string, source Source, onBehalfOf, runID *string) {
	switch a := a.(type) {
	case User:
		return ActorKindUser, a.ID, Source(a.Source), nil, nil
	case AgentKey:
		return ActorKindAgentKey, a.ID, Source(a.Source), nil, nil
	case Automation:
		return ActorKindAutomation, a.ID, SourceAutomation, &a.OwnerUserID, &a.RunID
	case System:
		var behalf *string
		if a.OnBehalfOf != "" {
			behalf = &a.OnBehalfOf
		}
		return ActorKindSystem, a.Worker.Key(), SourceWorker, behalf, nil
	default:
		panic(errNoActor)
	}
}

// ParseActor is the Actor stored as kind, id and source keys, with its
// on-behalf-of user and automation run ("" for none), as Columns wrote them.
// A system actor whose worker this release doesn't know reads as
// WorkerUnspecified. A row that fits no actor is an error.
func ParseActor(kind, id, source, onBehalfOf, runID string) (Actor, error) {
	var a Actor
	switch ParseActorKind(kind) {
	case ActorKindUser:
		a = User{ID: id, Source: UserSource(ParseSource(source))}
	case ActorKindAgentKey:
		a = AgentKey{ID: id, Source: KeySource(ParseSource(source))}
	case ActorKindAutomation:
		a = Automation{ID: id, RunID: runID, OwnerUserID: onBehalfOf}
	case ActorKindSystem:
		if ParseSource(source) != SourceWorker {
			return nil, fmt.Errorf("audit: a system actor's source is %q", source)
		}
		s := System{Worker: ParseWorker(id), OnBehalfOf: onBehalfOf}
		if !s.Worker.Valid() {
			return s, nil // a newer release's worker
		}
		a = s
	case ActorKindUnspecified:
		return nil, fmt.Errorf("audit: no actor kind %q", kind)
	}
	if err := validActor(a); err != nil {
		return nil, err
	}
	if _, _, s, behalf, run := Columns(a); s.Key() != source || (behalf == nil) != (onBehalfOf == "") || (run == nil) != (runID == "") {
		return nil, fmt.Errorf("audit: a %s actor stored with source %q, on-behalf-of %q and run %q", kind, source, onBehalfOf, runID)
	}
	return a, nil
}

// validActor checks a's fields: an id, a source of its kind, and the column
// widths.
func validActor(a Actor) error {
	switch a := a.(type) {
	case User:
		if !a.Source.Valid() {
			return fmt.Errorf("audit: a user's source is %d", a.Source)
		}
		return validID("user", a.ID, maxActorIDBytes)
	case AgentKey:
		if !a.Source.Valid() {
			return fmt.Errorf("audit: an agent key's source is %d", a.Source)
		}
		return validID("agent key", a.ID, maxActorIDBytes)
	case Automation:
		return errors.Join(validID("automation", a.ID, maxActorIDBytes), validID("automation run", a.RunID, maxRunIDBytes),
			validID("automation owner", a.OwnerUserID, maxActorIDBytes))
	case System:
		if !a.Worker.Valid() {
			return fmt.Errorf("audit: a system actor's worker is %d", a.Worker)
		}
		if len(a.OnBehalfOf) > maxActorIDBytes {
			return fmt.Errorf("audit: a system actor's on-behalf-of id is %d bytes", len(a.OnBehalfOf))
		}
		return nil
	default:
		return errNoActor
	}
}

// validID refuses an empty id, or one wider than its column.
func validID(what, id string, width int) error {
	switch {
	case id == "":
		return fmt.Errorf("audit: no %s id", what)
	case len(id) > width:
		return fmt.Errorf("audit: a %s id of %d bytes (at most %d)", what, len(id), width)
	}
	return nil
}
