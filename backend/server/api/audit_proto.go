package api

import (
	"fmt"
	"strings"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditEnum maps one of package audit's closed sets onto its proto enum,
// by name: a value's proto name is the enum's prefix and its key in
// capitals. Built once, from the generated name table, it panics when a
// Go value has no proto value, so a set and its enum can't drift apart
// unnoticed.
type auditEnum[T ~uint8 | ~uint16, P ~int32] struct {
	toProto   map[T]P
	fromProto map[P]T
}

// newAuditEnum maps members (every value of a set but Unspecified, whose
// key is key) onto the proto enum whose values are names, by prefix.
func newAuditEnum[T ~uint8 | ~uint16, P ~int32](prefix string, names map[string]int32, members []T, key func(T) string) auditEnum[T, P] {
	e := auditEnum[T, P]{toProto: make(map[T]P, len(members)), fromProto: make(map[P]T, len(members))}
	for _, v := range members {
		name := prefix + strings.ToUpper(key(v))
		n, ok := names[name]
		if !ok || n == 0 {
			panic(fmt.Sprintf("api: audit key %q has no proto value %s", key(v), name))
		}
		e.toProto[v], e.fromProto[P(n)] = P(n), v
	}
	return e
}

// proto is v's proto value; the enum's zero (UNSPECIFIED) for none.
func (e auditEnum[T, P]) proto(v T) P { return e.toProto[v] }

// from is p's value of the set; its zero (Unspecified) for a proto value
// the set doesn't have.
func (e auditEnum[T, P]) from(p P) T { return e.fromProto[p] }

// The audit log's closed sets as their proto enums.
var (
	auditActions = newAuditEnum[audit.Action, foundryv1.FoundryAuditAction](
		"FOUNDRY_AUDIT_ACTION_", foundryv1.FoundryAuditAction_value, audit.Actions(), audit.Action.Key)
	auditAreas = newAuditEnum[audit.Area, foundryv1.FoundryAuditArea](
		"FOUNDRY_AUDIT_AREA_", foundryv1.FoundryAuditArea_value, audit.Areas(), audit.Area.Key)
	auditResourceTypes = newAuditEnum[audit.ResourceType, foundryv1.FoundryAuditResourceType](
		"FOUNDRY_AUDIT_RESOURCE_TYPE_", foundryv1.FoundryAuditResourceType_value, audit.ResourceTypes(), audit.ResourceType.Key)
	auditActorKinds = newAuditEnum[audit.ActorKind, foundryv1.FoundryAuditActorKind](
		"FOUNDRY_AUDIT_ACTOR_KIND_", foundryv1.FoundryAuditActorKind_value, audit.ActorKinds(), audit.ActorKind.Key)
	auditSources = newAuditEnum[audit.Source, foundryv1.FoundryAuditSource](
		"FOUNDRY_AUDIT_SOURCE_", foundryv1.FoundryAuditSource_value, audit.Sources(), audit.Source.Key)
	auditWorkers = newAuditEnum[audit.Worker, foundryv1.FoundryAuditWorker](
		"FOUNDRY_AUDIT_WORKER_", foundryv1.FoundryAuditWorker_value, audit.Workers(), audit.Worker.Key)
)
