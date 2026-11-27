package api

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/ports"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// Who sees a finding (plan §11). Findings are computed once on the whole
// load. The host's callers and a reader see every one; a grantee holding the
// whole load does too; a grantee holding only some of it sees a finding iff the
// engine's `admit` says every read it shows or rests on would answer the same
// to them (Whole). `admit` reads no store and no Helix: its calls go on
// foundry-read's admit lane, never an interactive slot.

// viewer is who a findings call is for.
type viewer struct {
	grantee *access.Grantee
	// load is the current load a grantee's grants cover.
	load foundrymodel.FoundryLoadInputs
	// partial says the grantee holds only some of that load.
	partial bool
	// manager is an owner or admin: the callers that see variants and decide.
	manager bool
}

// whole says the viewer may see numbers of the whole load (counts, coverage,
// a hunt's last pass, what the notebook watches): everyone but a partial grantee.
func (v viewer) whole() bool { return !v.partial }

// viewerOf is the viewer of a call for workspaceID: a grantee with the load
// authorize admitted it on (an ontology's method), else the host's caller or a
// reader, whose role says whether they manage.
func (s *Service) viewerOf(ctx context.Context, workspaceID string) (viewer, error) {
	if g, ok := access.GranteeFrom(ctx); ok {
		v := viewer{grantee: &g}
		if l, ok := granteeLoad(ctx); ok {
			v.load, v.partial = l, l.Partial
		}
		return v, nil
	}
	if _, ok := access.CallerFrom(ctx).(access.Reader); ok {
		return viewer{}, nil
	}
	manager, err := s.manages(ctx, workspaceID)
	return viewer{manager: manager}, err
}

// manages reports whether the caller is an owner or admin of the workspace; a
// host that reads no roles has checked them in its front end.
func (s *Service) manages(ctx context.Context, workspaceID string) (bool, error) {
	if s.deps.People == nil {
		return true, nil
	}
	a := actor(ctx)
	if a.UserID == "" {
		return false, nil
	}
	m, err := s.deps.People.Member(ctx, workspaceID, a.UserID)
	if err != nil {
		return false, status.Errorf(codes.Unavailable, "read your role: %v", err)
	}
	return m.Role == ports.RoleOwner || m.Role == ports.RoleAdmin, nil
}

// admitScope is what an admit call needs: the grantee's visibility of one
// ontology's current load.
type admitScope struct {
	req        *foundryreadv1.ReadRequest
	versionID  string
	visibility string
	// hash names the visibility of this version for the open counts' cache.
	hash string
}

// admitScopeOf is the scope of a partial grantee on o, whose current load
// they hold only some of.
func (s *Service) admitScopeOf(ctx context.Context, g access.Grantee, o *foundrymodel.FoundryOntology, granted foundrymodel.FoundryLoadInputs) (*admitScope, error) {
	load, err := s.deps.DB.GetFoundryLoad(ctx, o.ID, granted.LoadID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "load not found")
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get load: %v", err)
	}
	v, err := s.loadOntologyVersion(ctx, o.ID, load.VersionID)
	if err != nil {
		return nil, err
	}
	var def ontologyagent.Definition
	if err := json.Unmarshal(v.Definition, &def); err != nil || v.Format != foundrymodel.OntologyFormatAgentBundle {
		return nil, status.Errorf(codes.Internal, "the load's version %s is not an ontology agent draft", v.ID)
	}
	visibility, err := s.granteeVisibility(ctx, g, load.ID)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(v.ID + "\x00" + visibility))
	return &admitScope{
		req: &foundryreadv1.ReadRequest{
			WorkspaceId: o.WorkspaceID, OntologyId: o.ID, LoadId: load.ID, OntologyVersion: load.OntologyVersion(),
			OntologyToml: def.OntologyTOML, MappingsToml: def.MappingsTOML, VisibilityJson: visibility, Lane: foundryreadv1.ReadLane_READ_LANE_ADMIT,
		},
		versionID: v.ID, visibility: visibility, hash: hex.EncodeToString(sum[:]),
	}, nil
}

// verdictCache is an in-process LRU of admit's verdicts, by sha256(version
// id, visibility, read key). `admit` is pure in those, so an entry never goes
// stale; only whole verdicts matter to a viewer, so that is all it keeps.
type verdictCache struct {
	mu    sync.Mutex
	order *list.List
	byKey map[[32]byte]*list.Element
}

// verdictCacheSize bounds the cache: a key is 32 bytes and a bool.
const verdictCacheSize = 50_000

type verdictEntry struct {
	key   [32]byte
	whole bool
}

func verdictKey(scope *admitScope, readKey string) [32]byte {
	return sha256.Sum256([]byte(scope.versionID + "\x00" + scope.visibility + "\x00" + readKey))
}

func (c *verdictCache) get(k [32]byte) (whole, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byKey[k]
	if !ok {
		return false, false
	}
	c.order.MoveToFront(e)
	return e.Value.(verdictEntry).whole, true
}

func (c *verdictCache) put(k [32]byte, whole bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byKey == nil {
		c.order, c.byKey = list.New(), map[[32]byte]*list.Element{}
	}
	if e, ok := c.byKey[k]; ok {
		e.Value = verdictEntry{k, whole}
		c.order.MoveToFront(e)
		return
	}
	c.byKey[k] = c.order.PushFront(verdictEntry{k, whole})
	for c.order.Len() > verdictCacheSize {
		last := c.order.Back()
		delete(c.byKey, last.Value.(verdictEntry).key)
		c.order.Remove(last)
	}
}

// Admit calls carry at most admitItems items and admitBytes bytes of reads
// (a Read request is at most 64 KiB, ontologyagent.MaxReadsBytes).
const (
	admitItems = 500
	admitBytes = 48 << 10
)

// wholeReads says, for each of reads (by read key), whether the engine's admit
// answers it Whole for the scope's viewer; the cache answers what it holds. A
// call that fails is an error: nothing is shown on a guess.
func (s *Service) wholeReads(ctx context.Context, sc *admitScope, reads map[string]json.RawMessage) (map[string]bool, error) {
	out := make(map[string]bool, len(reads))
	var ask []string
	for key := range reads {
		if whole, ok := s.admits.get(verdictKey(sc, key)); ok {
			out[key] = whole
			continue
		}
		ask = append(ask, key)
	}
	for len(ask) > 0 {
		n, size := 0, 0
		for n < len(ask) && n < admitItems && (n == 0 || size+len(reads[ask[n]]) <= admitBytes) {
			size += len(reads[ask[n]])
			n++
		}
		batch := ask[:n]
		ask = ask[n:]
		items := make([]json.RawMessage, len(batch))
		for i, key := range batch {
			items[i] = reads[key]
		}
		verdicts, err := s.admitCall(ctx, sc, items)
		if err != nil {
			return nil, err
		}
		for i, key := range batch {
			out[key] = verdicts[i]
			s.admits.put(verdictKey(sc, key), verdicts[i])
		}
	}
	return out, nil
}

// admitCall asks the engine's admit of items on the admit lane: one verdict
// each, true for Whole.
func (s *Service) admitCall(ctx context.Context, sc *admitScope, items []json.RawMessage) ([]bool, error) {
	if s.deps.FoundryRead == nil {
		return nil, status.Error(codes.Unavailable, "findings can't be checked against your access here: graph reads are not available")
	}
	reads, err := ontologyagent.NewReads(ontologyagent.AdmitRead{Items: items})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode admit: %v", err)
	}
	body, err := json.Marshal(reads)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encode admit: %v", err)
	}
	req := proto.Clone(sc.req).(*foundryreadv1.ReadRequest) // a copy: the scope is shared by the batches
	req.ReadsJson = string(body)
	resp, err := s.deps.FoundryRead.Read(ctx, req)
	if err != nil {
		return nil, err
	}
	res, err := ontologyagent.ParseReadResult([]byte(resp.GetResultJson()), reads, 0)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "the graph reader returned an access answer Helix can't read: %v", err)
	}
	answered, _ := res.Outcomes[0].(ontologyagent.Answered)
	admit, ok := answered.Answer.(ontologyagent.AdmitAnswer)
	if !ok || len(admit.Verdicts) != len(items) {
		return nil, status.Error(codes.Internal, "the graph reader returned an access answer Helix can't read")
	}
	out := make([]bool, len(items))
	for i, v := range admit.Verdicts {
		_, out[i] = v.(ontologyagent.VerdictWhole)
	}
	return out, nil
}

// shownFinding is a finding a viewer may see, and what of it.
type shownFinding struct {
	f    *foundrymodel.FoundryFinding
	view findingView
}

// visibleFindings keeps of fs the findings a partial grantee may see: every
// read a finding shows or rests on (its stored read keys) must be Whole for
// them. A decision's verified flips are judged by their own impact read: one
// that isn't Whole is left out, with its evidence, and the decision still shows
// (it never shows other flips than its own). Reads are deduplicated across the
// page and answered from the cache where they can be; the contexts of the
// findings with reads to ask about are read one by one, since a page carries none.
func (s *Service) visibleFindings(ctx context.Context, sc *admitScope, o *foundrymodel.FoundryOntology, fs []*foundrymodel.FoundryFinding) ([]shownFinding, error) {
	type need struct {
		keys []string
		// flips are the keys of the impact reads of verified flips.
		flips map[string]bool
	}
	needs := make([]need, len(fs))
	reads := map[string]json.RawMessage{}
	for i, f := range fs {
		if err := json.Unmarshal(f.ReadKeys, &needs[i].keys); err != nil {
			return nil, status.Errorf(codes.Internal, "finding %s's read keys do not read: %v", f.Fingerprint, err)
		}
		if f.Kind == foundrymodel.FindingDecision {
			body, err := findings.ParseBody(f.Body)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "finding %s's body does not read: %v", f.Fingerprint, err)
			}
			needs[i].flips = map[string]bool{}
			for _, fl := range body.(findings.Decision).Flips {
				if r, ok := fl.(findings.RemovalFlip); ok {
					key, err := impactKey(r)
					if err != nil {
						return nil, status.Errorf(codes.Internal, "finding %s's flip does not read: %v", f.Fingerprint, err)
					}
					needs[i].flips[key] = true
				}
			}
		}
		unknown := false
		for _, key := range needs[i].keys {
			if _, ok := s.admits.get(verdictKey(sc, key)); !ok {
				unknown = true
			}
		}
		if !unknown {
			continue
		}
		if len(f.Context) == 0 {
			full, err := s.deps.DB.GetFoundryFinding(ctx, o.ID, f.Fingerprint)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "get finding %s: %v", f.Fingerprint, err)
			}
			f.Context = full.Context
		}
		var ctxReads []json.RawMessage
		if err := json.Unmarshal(f.Context, &ctxReads); err != nil {
			return nil, status.Errorf(codes.Internal, "finding %s's context does not read: %v", f.Fingerprint, err)
		}
		for _, r := range ctxReads {
			key, err := findings.ReadKey(r)
			if err != nil {
				return nil, status.Errorf(codes.Internal, "finding %s's context does not read: %v", f.Fingerprint, err)
			}
			reads[key] = r
		}
	}
	// What the cache lacks is asked once; a key with no read (a context that
	// doesn't hold it) has no verdict, which is refused below.
	verdicts, err := s.wholeReads(ctx, sc, reads)
	if err != nil {
		return nil, err
	}
	whole := func(key string) (bool, bool) {
		if w, ok := verdicts[key]; ok {
			return w, true
		}
		return s.admits.get(verdictKey(sc, key))
	}
	var out []shownFinding
next:
	for i, f := range fs {
		view := findingView{hide: map[string]bool{}}
		for _, key := range needs[i].keys {
			w, known := whole(key)
			switch {
			case w:
			case known && needs[i].flips[key]:
				view.hide[key] = true
			default:
				continue next
			}
		}
		out = append(out, shownFinding{f: f, view: view})
	}
	return out, nil
}
