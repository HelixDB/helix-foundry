package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// The findings' closed sets are the store's column values (lower case); their
// enums name the same words in upper case after a prefix, so one pair of
// functions converts every one of them. A value no enum names is UNSPECIFIED,
// which a filter reads as all and a response never carries.

type enumPrefix string

const (
	kindPrefix      enumPrefix = "FOUNDRY_FINDING_KIND_"
	statusPrefix    enumPrefix = "FOUNDRY_FINDING_STATUS_"
	tabPrefix       enumPrefix = "FOUNDRY_FINDING_TAB_"
	familyPrefix    enumPrefix = "FOUNDRY_FINDING_FAMILY_"
	originPrefix    enumPrefix = "FOUNDRY_FINDING_ORIGIN_"
	challengePrefix enumPrefix = "FOUNDRY_FINDING_CHALLENGE_"
	dirPrefix       enumPrefix = "FOUNDRY_FINDING_DIRECTION_"
	dismissPrefix   enumPrefix = "FOUNDRY_DISMISS_REASON_"
	stalePrefix     enumPrefix = "FOUNDRY_FINDING_STALE_REASON_"
	actionPrefix    enumPrefix = "FOUNDRY_FINDING_ACTION_KIND_"
	runStatePrefix  enumPrefix = "FOUNDRY_FINDING_RUN_STATUS_"
	runReasonPrefix enumPrefix = "FOUNDRY_FINDING_RUN_REASON_"
	agentPrefix     enumPrefix = "FOUNDRY_FINDING_AGENT_STATE_"
	outcomePrefix   enumPrefix = "FOUNDRY_HUNT_OUTCOME_"
	whyPrefix       enumPrefix = "FOUNDRY_HUNT_VARIANT_WHY_"
	directionPrefix enumPrefix = "FOUNDRY_GOAL_DIRECTION_"
)

// enumOf is the enum value of values (an enum's generated name map) that name
// spells after prefix; 0, UNSPECIFIED, for a name it has none for.
func enumOf[E ~int32](values map[string]int32, p enumPrefix, name string) E {
	return E(values[string(p)+strings.ToUpper(name)])
}

// nameOf is the column value an enum stands for, "" for UNSPECIFIED.
func nameOf(e fmt.Stringer, p enumPrefix) string {
	name := strings.ToLower(strings.TrimPrefix(e.String(), string(p)))
	if name == "unspecified" {
		return ""
	}
	return name
}

func kindEnum(k foundrymodel.FindingKind) foundryv1.FoundryFindingKind {
	return enumOf[foundryv1.FoundryFindingKind](foundryv1.FoundryFindingKind_value, kindPrefix, string(k))
}

func statusEnum(name string) foundryv1.FoundryFindingStatus {
	return enumOf[foundryv1.FoundryFindingStatus](foundryv1.FoundryFindingStatus_value, statusPrefix, name)
}

func tabEnum(t foundrymodel.FindingTab) foundryv1.FoundryFindingTab {
	return enumOf[foundryv1.FoundryFindingTab](foundryv1.FoundryFindingTab_value, tabPrefix, string(t))
}

func directionEnum(d foundrymodel.FindingDir) foundryv1.FoundryFindingDirection {
	return enumOf[foundryv1.FoundryFindingDirection](foundryv1.FoundryFindingDirection_value, dirPrefix, string(d))
}

// findingView is what a viewer is shown of a finding beyond the whole of it.
type findingView struct {
	// hide holds the keys of reads that are not whole for a partial grantee:
	// a verified flip whose impact read is one is left out, with its evidence.
	hide map[string]bool
	// proof says to send the finding's proof (Get only).
	proof bool
}

// findingProto is a stored finding as the API sends it. Its words, body and
// targets are read without trust: a stored value that does not read is an
// error, never a guess.
func findingProto(f *foundrymodel.FoundryFinding, v findingView) (*foundryv1.FoundryFinding, error) {
	out := &foundryv1.FoundryFinding{
		Fingerprint: f.Fingerprint, Kind: kindEnum(f.Kind), Tab: tabEnum(f.Tab),
		Family:    enumOf[foundryv1.FoundryFindingFamily](foundryv1.FoundryFindingFamily_value, familyPrefix, string(f.Family)),
		Origin:    enumOf[foundryv1.FoundryFindingOrigin](foundryv1.FoundryFindingOrigin_value, originPrefix, string(f.Origin)),
		Challenge: enumOf[foundryv1.FoundryFindingChallenge](foundryv1.FoundryFindingChallenge_value, challengePrefix, string(f.Challenge)),
		Score:     &foundryv1.FoundryFindingScore{Score: f.Score, Relevance: f.Relevance, Magnitude: f.Magnitude, Confidence: f.Confidence, Novelty: f.Novelty},
		GoalId:    f.GoalID, LoadId: f.LastLoadID, RunId: f.LastRunID,
		FirstSeenAt: timestamppb.New(f.FirstSeenAt), LastSeenAt: timestamppb.New(f.LastSeenAt), LastCheckedAt: timestamppb.New(f.LastCheckedAt),
		DecidedByUserId: f.DecidedBy,
	}
	if f.DecidedAt != nil {
		out.DecidedAt = timestamppb.New(*f.DecidedAt)
	}
	if err := statusProto(f, out); err != nil {
		return nil, err
	}
	var err error
	if out.Segments, err = segmentsProto(f.Text); err != nil {
		return nil, fmt.Errorf("finding %s's words: %w", f.Fingerprint, err)
	}
	if out.Targets, err = targetsProto(f.Targets); err != nil {
		return nil, fmt.Errorf("finding %s's targets: %w", f.Fingerprint, err)
	}
	if err := bodyProto(f.Body, v, out); err != nil {
		return nil, fmt.Errorf("finding %s's body: %w", f.Fingerprint, err)
	}
	if f.Proof != nil {
		out.AskedOn = f.Proof.AskedOn.UTC().Format(time.DateOnly)
		if v.proof {
			raw, err := proofFor(f.Proof.JSON, out, v)
			if err != nil {
				return nil, fmt.Errorf("finding %s's proof: %w", f.Fingerprint, err)
			}
			out.Proof = &foundryv1.FoundryFindingProof{Json: string(raw), Hash: f.Proof.Hash, AskedOn: out.AskedOn}
			if f.Proof.ExpiredAt != nil {
				out.Proof.ExpiredAt = timestamppb.New(*f.Proof.ExpiredAt)
			}
		}
	}
	return out, nil
}

// statusProto sets a finding's status and what goes with it: who accepted it
// and what, why a lead was dismissed, and why and from what it went stale.
func statusProto(f *foundrymodel.FoundryFinding, out *foundryv1.FoundryFinding) error {
	out.Status = statusEnum(f.Status.Name())
	switch st := f.Status.(type) {
	case foundrymodel.FindingAccepted:
		acc := &foundryv1.FoundryFindingAcceptance{OptionId: st.Option, ProofHash: st.ProofHash, ByUserId: f.DecidedBy}
		if f.DecidedAt != nil {
			acc.At = timestamppb.New(*f.DecidedAt)
		}
		out.Accepted = acc
	case foundrymodel.FindingDismissed:
		if lead, ok := st.Why.(foundrymodel.DismissalLead); ok {
			reason := enumOf[foundryv1.FoundryDismissReason](foundryv1.FoundryDismissReason_value, dismissPrefix, string(lead.Reason))
			out.DismissReason = &reason
		}
	case foundrymodel.FindingStale:
		stale := &foundryv1.FoundryFindingStale{
			Reason: enumOf[foundryv1.FoundryFindingStaleReason](foundryv1.FoundryFindingStaleReason_value, stalePrefix, st.Reason.Code()),
			Was:    statusEnum(st.Was.Name()),
		}
		if d := st.Reason.Detail(); len(d) > 0 {
			if err := json.Unmarshal(d, &stale.Detail); err != nil {
				return fmt.Errorf("stale detail: %w", err)
			}
		}
		if f.StaleAt != nil {
			stale.At = timestamppb.New(*f.StaleAt)
		}
		out.Stale = stale
	}
	return nil
}

// segmentsProto reads a finding's stored words: [{"text"} | {"value", "slot",
// "evidence", "pointer"}].
func segmentsProto(raw json.RawMessage) ([]*foundryv1.FoundryFindingSegment, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var parts []struct {
		Text     *string `json:"text"`
		Value    *string `json:"value"`
		Slot     string  `json:"slot"`
		Evidence string  `json:"evidence"`
		Pointer  string  `json:"pointer"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, err
	}
	out := make([]*foundryv1.FoundryFindingSegment, 0, len(parts))
	for i, p := range parts {
		switch {
		case p.Text != nil && p.Value == nil:
			out = append(out, &foundryv1.FoundryFindingSegment{Part: &foundryv1.FoundryFindingSegment_Text{Text: *p.Text}})
		case p.Value != nil && p.Text == nil:
			out = append(out, &foundryv1.FoundryFindingSegment{Part: &foundryv1.FoundryFindingSegment_Value{Value: &foundryv1.FoundryFindingSegmentValue{
				Display: *p.Value, Slot: p.Slot, Evidence: p.Evidence, Pointer: p.Pointer}}})
		default:
			return nil, fmt.Errorf("segment %d is neither text nor a value", i)
		}
	}
	return out, nil
}

// targetsProto reads a finding's stored targets, the findings.Target list.
func targetsProto(raw json.RawMessage) ([]*foundryv1.FoundryFindingEntity, error) {
	ts, err := targetsOf(raw)
	if err != nil {
		return nil, err
	}
	out := make([]*foundryv1.FoundryFindingEntity, 0, len(ts))
	for _, t := range ts {
		out = append(out, &foundryv1.FoundryFindingEntity{Type: t.Type, Id: t.ID, Label: t.Label})
	}
	return out, nil
}

func targetsOf(raw json.RawMessage) ([]findings.Target, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var ts []findings.Target
	if err := json.Unmarshal(raw, &ts); err != nil {
		return nil, err
	}
	return ts, nil
}

func claimIDs(ids []findings.ClaimID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return out
}

// bodyProto sets the typed body: through findings.ParseBody, so a body of
// another shape is an error, with a decision's flips read from the stored JSON
// (their operand and removal trees go out as JSON, parsed without trust by the
// client) and a verified flip left out when its impact read is hidden.
func bodyProto(raw json.RawMessage, v findingView, out *foundryv1.FoundryFinding) error {
	body, err := findings.ParseBody(raw)
	if err != nil {
		return err
	}
	switch b := body.(type) {
	case findings.Insight:
		out.Body = &foundryv1.FoundryFinding_Insight{Insight: &foundryv1.FoundryFindingInsight{Claims: claimIDs(b.Claims)}}
	case findings.Change:
		out.Body = &foundryv1.FoundryFinding_Change{Change: &foundryv1.FoundryFindingChange{
			Before: string(b.Before), After: string(b.After), Dir: directionEnum(b.Dir), Claims: claimIDs(b.Claims)}}
	case findings.Emerging:
		out.Body = &foundryv1.FoundryFinding_Emerging{Emerging: &foundryv1.FoundryFindingEmerging{
			Claims: claimIDs(b.Claims), Since: b.Since.String(), Loads: uint32(b.Loads), Dir: directionEnum(b.Dir)}}
	case findings.Lead:
		lead := &foundryv1.FoundryFindingLead{
			GoalId: string(b.Goal), Subject: &foundryv1.FoundryFindingEntity{Type: b.Subject.Type, Id: b.Subject.ID},
			CriteriaRev: b.CriteriaRev, Alt: uint32(b.Alt), Match: claimIDs(b.Match), Gap: claimIDs(b.Gap),
		}
		if b.Success != nil {
			s := string(*b.Success)
			lead.Success = &s
		}
		out.Body = &foundryv1.FoundryFinding_Lead{Lead: lead}
	case findings.Decision:
		d := &foundryv1.FoundryFindingDecision{
			Action: enumOf[foundryv1.FoundryFindingActionKind](foundryv1.FoundryFindingActionKind_value, actionPrefix, string(b.Action.Kind)),
			GoalId: string(b.Goal), RestsOn: claimIDs(b.RestsOn), Tradeoff: b.Tradeoff,
		}
		for _, t := range b.Action.Targets {
			d.ActionTargets = append(d.ActionTargets, &foundryv1.FoundryFindingEntity{Type: t.Type, Id: t.ID})
		}
		for _, o := range b.Options {
			opt := &foundryv1.FoundryFindingOption{Id: o.ID, Label: o.Label, Cost: o.Cost, DoNothing: o.DoNothing}
			if o.Serves != nil {
				s := string(*o.Serves)
				opt.ServesGoalId = &s
			}
			d.Options = append(d.Options, opt)
		}
		if d.Flips, err = flipsProto(raw, b.Flips, v); err != nil {
			return err
		}
		out.Body = &foundryv1.FoundryFinding_Decision{Decision: d}
	default:
		return fmt.Errorf("body %T", body)
	}
	return nil
}

// flipsProto is a decision's flips for its viewer: each threshold flip, and
// each verified one whose impact read is whole for them. flips are the decoded
// ones; raw is the body they came from, whose trees go out as stored.
func flipsProto(raw json.RawMessage, flips []findings.Flip, v findingView) ([]*foundryv1.FoundryFindingFlip, error) {
	var stored struct {
		Flips []struct {
			Margin json.RawMessage `json:"margin"`
			Change json.RawMessage `json:"change"`
		} `json:"flips"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil || len(stored.Flips) != len(flips) {
		return nil, fmt.Errorf("a decision's flips do not read")
	}
	var out []*foundryv1.FoundryFindingFlip
	for i, f := range flips {
		switch f := f.(type) {
		case findings.ThresholdFlip:
			out = append(out, &foundryv1.FoundryFindingFlip{Flip: &foundryv1.FoundryFindingFlip_Threshold{
				Threshold: &foundryv1.FoundryFindingThresholdFlip{Claim: string(f.Claim), MarginJson: string(stored.Flips[i].Margin)}}})
		case findings.RemovalFlip:
			key, err := impactKey(f)
			if err != nil {
				return nil, err
			}
			if v.hide[key] {
				continue
			}
			out = append(out, &foundryv1.FoundryFindingFlip{Flip: &foundryv1.FoundryFindingFlip_Verified{
				Verified: &foundryv1.FoundryFindingVerifiedFlip{RemovalJson: string(stored.Flips[i].Change), Impact: string(f.Impact), Pred: f.Pred}}})
		}
	}
	return out, nil
}

// impactKey is the key of the read that verified a removal flip.
func impactKey(f findings.RemovalFlip) (string, error) {
	read, err := findings.ImpactRead(f.Change, f.Pred)
	if err != nil {
		return "", err
	}
	return findings.ReadKey(read)
}

// proofFor is a finding's proof JSON for its viewer: without the evidence of a
// flip whose impact read is hidden from them.
func proofFor(raw json.RawMessage, out *foundryv1.FoundryFinding, v findingView) ([]byte, error) {
	if len(v.hide) == 0 {
		return raw, nil
	}
	var shown []string
	for _, f := range out.GetDecision().GetFlips() {
		if f.GetVerified() != nil {
			shown = append(shown, f.GetVerified().Impact)
		}
	}
	var proof map[string]json.RawMessage
	if err := json.Unmarshal(raw, &proof); err != nil {
		return nil, err
	}
	var evidence []json.RawMessage
	if err := json.Unmarshal(proof["evidence"], &evidence); err != nil {
		return nil, err
	}
	kept := make([]json.RawMessage, 0, len(evidence))
	for _, e := range evidence {
		var head struct {
			ID   string          `json:"id"`
			Read json.RawMessage `json:"read"`
		}
		if err := json.Unmarshal(e, &head); err != nil {
			return nil, err
		}
		key, err := findings.ReadKey(head.Read)
		if err != nil {
			return nil, err
		}
		if v.hide[key] && !slices.Contains(shown, head.ID) {
			continue
		}
		kept = append(kept, e)
	}
	var err error
	if proof["evidence"], err = json.Marshal(kept); err != nil {
		return nil, err
	}
	return json.Marshal(proof)
}
