package api

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// auditPathKind is where a value of an audit event comes from.
type auditPathKind uint8

const (
	// pathNone is no value.
	pathNone auditPathKind = iota
	// pathField is a field of the call's request or response.
	pathField
	// pathCase is the name of the set member of one of the request's
	// oneofs: what kind of choice a call made, never its value.
	pathCase
	// pathBefore is a resource's name, read before the handler changes it
	// (auditNameBefore).
	pathBefore
	// pathStage is the store's, supplied inside the change's transaction
	// (audit.Pending.Stage).
	pathStage
	// pathWorkspace is the event's workspace id: a workspace-wide setting's
	// resource.
	pathWorkspace
)

// auditSide is the message a field or case path reads.
type auditSide uint8

const (
	request auditSide = iota + 1
	response
)

// auditPath is where one of an audit event's values comes from. A field
// or case path names its fields by their proto names, dotted through
// singular message fields from the request or response; resolve binds it
// to its descriptors once, when the catalog loads, and refuses one that
// names no field.
type auditPath struct {
	kind   auditPathKind
	side   auditSide
	dotted string
	// hops are the singular message fields from the message to the leaf's.
	hops []protoreflect.FieldDescriptor
	// leaf is a field path's field.
	leaf protoreflect.FieldDescriptor
	// oneof is a case path's oneof.
	oneof protoreflect.OneofDescriptor
}

// rq is the request's field at dotted.
func rq(dotted string) auditPath { return auditPath{kind: pathField, side: request, dotted: dotted} }

// rs is the response's field at dotted.
func rs(dotted string) auditPath { return auditPath{kind: pathField, side: response, dotted: dotted} }

// rqCase is the name of the set member of the request's oneof at dotted.
func rqCase(dotted string) auditPath { return auditPath{kind: pathCase, side: request, dotted: dotted} }

var (
	// readBefore is a resource's name as it was before the call.
	readBefore = auditPath{kind: pathBefore}
	// fromStore is what the store stages inside the change's transaction.
	fromStore = auditPath{kind: pathStage}
	// theWorkspace is the event's workspace id.
	theWorkspace = auditPath{kind: pathWorkspace}
)

// auditDenied are the leaf names a kept value may never have, whatever
// message it is in, compared without case: secrets, and content a person
// or agent wrote. A case path keeps only a member's name, so it is exempt.
var auditDenied = map[string]bool{
	"secret": true, "token": true, "password": true, "api_key": true, "key": true, "credential": true, "config": true,
	"code": true, "command": true, "verifier": true, "challenge": true, "state": true, "text": true, "goal": true,
	"question": true, "prompt": true, "content": true, "body": true, "note": true, "email": true, "input": true,
	"output": true, "payload": true, "spec_json": true, "answers": true, "definition": true, "layout": true,
	"query": true, "data": true, "summary": true, "url": true, "uri": true,
}

// auditKeepAllowed are the kept paths (method, then side and dotted path)
// excepted from auditDenied. None: a test pins the list.
var auditKeepAllowed = map[string]bool{}

// auditUse is what a path is resolved for, which decides the leaves it may
// end in.
type auditUse uint8

const (
	// useString is a workspace, resource id, name or ontology: a singular
	// string.
	useString auditUse = iota + 1
	// useKeep is a kept value: a singular scalar, enum or Timestamp that
	// isn't bytes or denied, or a case.
	useKeep
	// useCount is a count: a repeated field.
	useCount
)

// timestampName is google.protobuf.Timestamp, the one message a kept value
// may be.
const timestampName protoreflect.FullName = "google.protobuf.Timestamp"

// resolve binds p's fields in in or out, as its side says, for use. It
// refuses a path that names no field, passes through a repeated or
// non-message field, or ends in a leaf use doesn't take.
func (p *auditPath) resolve(in, out protoreflect.MessageDescriptor, use auditUse) error {
	if p.kind != pathField && p.kind != pathCase {
		return nil
	}
	if use == useCount && p.kind != pathField {
		return fmt.Errorf("a count of a case %q", p.dotted)
	}
	md := in
	if p.side == response {
		md = out
	}
	names := strings.Split(p.dotted, ".")
	p.hops = nil
	for _, name := range names[:len(names)-1] {
		fd := md.Fields().ByName(protoreflect.Name(name))
		if fd == nil || fd.Kind() != protoreflect.MessageKind || fd.Cardinality() == protoreflect.Repeated {
			return fmt.Errorf("%s has no singular message field %q (of %q)", md.FullName(), name, p.dotted)
		}
		p.hops = append(p.hops, fd)
		md = fd.Message()
	}
	last := protoreflect.Name(names[len(names)-1])
	if p.kind == pathCase {
		if p.oneof = md.Oneofs().ByName(last); p.oneof == nil || p.oneof.IsSynthetic() {
			return fmt.Errorf("%s has no oneof %q (of %q)", md.FullName(), last, p.dotted)
		}
		return nil
	}
	if p.leaf = md.Fields().ByName(last); p.leaf == nil {
		return fmt.Errorf("%s has no field %q (of %q)", md.FullName(), last, p.dotted)
	}
	return checkLeaf(p.leaf, p.dotted, use)
}

// checkLeaf refuses a leaf use doesn't take.
func checkLeaf(fd protoreflect.FieldDescriptor, dotted string, use auditUse) error {
	if fd.IsMap() {
		return fmt.Errorf("%q is a map", dotted)
	}
	repeated := fd.Cardinality() == protoreflect.Repeated
	switch use {
	case useCount:
		if !repeated {
			return fmt.Errorf("a count of %q, which isn't repeated", dotted)
		}
		return nil
	case useString:
		if repeated || fd.Kind() != protoreflect.StringKind {
			return fmt.Errorf("%q isn't a singular string", dotted)
		}
		return nil
	case useKeep:
		switch {
		case repeated:
			return fmt.Errorf("a kept %q is repeated", dotted)
		case fd.Kind() == protoreflect.BytesKind || fd.Kind() == protoreflect.GroupKind:
			return fmt.Errorf("a kept %q is %s", dotted, fd.Kind())
		case fd.Kind() == protoreflect.MessageKind && fd.Message().FullName() != timestampName:
			return fmt.Errorf("a kept %q is a %s message", dotted, fd.Message().FullName())
		}
		return nil
	default:
		panic(fmt.Sprintf("api: audit path use %d", use))
	}
}

// denied reports whether a kept path's leaf has a denied name.
func (p auditPath) denied() bool {
	return p.kind == pathField && auditDenied[strings.ToLower(string(p.leaf.Name()))]
}

// key is the side and dotted path that names p in auditKeepAllowed.
func (p auditPath) key() string {
	if p.side == response {
		return "rs." + p.dotted
	}
	return "rq." + p.dotted
}

// message is the message p's leaf or oneof is in, from m, the side's
// message; false where a hop is unset.
func (p auditPath) message(m protoreflect.Message) (protoreflect.Message, bool) {
	for _, fd := range p.hops {
		if !m.Has(fd) {
			return nil, false
		}
		m = m.Get(fd).Message()
	}
	return m, true
}

// text is p's value as an event keeps it, read from m, the side's message;
// false when p reads another side or the value is unset: an unset hop or
// field with presence, an empty string, an enum's zero, or no oneof member.
func (p auditPath) text(side auditSide, m protoreflect.Message) (string, bool) {
	if p.side != side || (p.kind != pathField && p.kind != pathCase) {
		return "", false
	}
	m, ok := p.message(m)
	if !ok {
		return "", false
	}
	if p.kind == pathCase {
		fd := m.WhichOneof(p.oneof)
		if fd == nil {
			return "", false
		}
		return string(fd.Name()), true
	}
	if p.leaf.HasPresence() && !m.Has(p.leaf) {
		return "", false
	}
	return leafText(p.leaf, m.Get(p.leaf))
}

// count is the length of p's repeated field in m, the side's message; false
// when p reads another side or a hop is unset.
func (p auditPath) count(side auditSide, m protoreflect.Message) (int, bool) {
	if p.side != side || p.kind != pathField {
		return 0, false
	}
	m, ok := p.message(m)
	if !ok {
		return 0, false
	}
	return m.Get(p.leaf).List().Len(), true
}

// leafText is v, the value of fd, as text: a string as it is, numbers and
// bools as Go writes them, an enum by its value's name and a Timestamp in
// RFC 3339, UTC. False for an empty string or an enum's zero.
func leafText(fd protoreflect.FieldDescriptor, v protoreflect.Value) (string, bool) {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return v.String(), v.String() != ""
	case protoreflect.BoolKind:
		return strconv.FormatBool(v.Bool()), true
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return strconv.FormatInt(v.Int(), 10), true
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return strconv.FormatUint(v.Uint(), 10), true
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64), true
	case protoreflect.EnumKind:
		n := v.Enum()
		if n == 0 {
			return "", false
		}
		if value := fd.Enum().Values().ByNumber(n); value != nil {
			return string(value.Name()), true
		}
		return strconv.Itoa(int(n)), true
	case protoreflect.MessageKind:
		ts := v.Message()
		fields := ts.Descriptor().Fields()
		at := time.Unix(ts.Get(fields.ByName("seconds")).Int(), ts.Get(fields.ByName("nanos")).Int())
		return at.UTC().Format(time.RFC3339Nano), true
	case protoreflect.BytesKind, protoreflect.GroupKind:
		panic(fmt.Sprintf("api: an audit path kept %s %s", fd.Kind(), fd.FullName()))
	default:
		panic(fmt.Sprintf("api: an audit path kept a field of kind %s", fd.Kind()))
	}
}

// methodDescriptor is the method a gRPC full method name ("/pkg.Service/Method") names.
func methodDescriptor(fullMethod string) (protoreflect.MethodDescriptor, error) {
	service, method, ok := strings.Cut(strings.TrimPrefix(fullMethod, "/"), "/")
	if !ok {
		return nil, fmt.Errorf("%q is no full method name", fullMethod)
	}
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(service))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fullMethod, err)
	}
	sd, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, fmt.Errorf("%s names no service", fullMethod)
	}
	md := sd.Methods().ByName(protoreflect.Name(method))
	if md == nil {
		return nil, fmt.Errorf("%s names no method of %s", fullMethod, service)
	}
	return md, nil
}
