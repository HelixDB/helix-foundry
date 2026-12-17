package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	_ "github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/evals/prodsample"
)

// sampleDSNEnv names the database a sample reads: never a flag, so the
// password stays out of argv and shell history.
const sampleDSNEnv = "FOUNDRY_SAMPLE_DSN"

const sampleUsage = `usage: foundry-evals sample <flow> --out DIR|s3://BUCKET/PREFIX --since YYYY-MM-DD --seed S [flags]
       foundry-evals merge-labels <eval> --to-label FILE --labels FILE --out FILE

sample reads the Foundry database $` + sampleDSNEnv + ` names (a read-only role:
it reads in a read-only transaction whatever the role) and writes, under
OUT/<flow>/: cases.json (cases whose gold needs no person), to-label.jsonl
(real inputs a person labels) and summary.json (counts only). What it writes
is customer data: an encrypted S3 prefix, or a directory on a box that is
deleted after, never the repository.

flows: ` + "%s" + `

flags:
  --since DATE           the earliest row read (required)
  --seed S               orders the pick (required): the same seed, the same pick
  --limit N              the most cases a flow writes (default 200)
  --per-workspace N      the most one workspace gives (default 3)
  --exclude-domain D     leave out people of this email domain (repeatable;
                         default helix-db.com)

merge-labels joins to-label.jsonl with labels.jsonl (one {"id", "gold"} a
line, written by a person) into a cases file the eval loads, tagged
gold:human, and refuses a label of no row, a row labelled twice or a file
<eval> doesn't load.
`

type domains []string

func (d *domains) String() string     { return strings.Join(*d, ",") }
func (d *domains) Set(v string) error { *d = append(*d, v); return nil }

func runSample(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	refused := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "foundry-evals sample: %v\n\n"+sampleUsage, err, strings.Join(prodsample.FlowNames(), ", "))
		return exitRefused
	}
	if len(args) == 0 {
		return refused(errors.New("name a flow"))
	}
	flow, ok := prodsample.Flows[args[0]]
	if !ok {
		return refused(fmt.Errorf("no flow %q", args[0]))
	}
	fs := flag.NewFlagSet("sample", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := fs.String("out", "", "")
	since := fs.String("since", "", "")
	seed := fs.String("seed", "", "")
	limit := fs.Int("limit", 200, "")
	perWorkspace := fs.Int("per-workspace", 3, "")
	var exclude domains
	fs.Var(&exclude, "exclude-domain", "")
	if err := fs.Parse(args[1:]); err != nil {
		return refused(err)
	}
	if fs.NArg() > 0 {
		return refused(fmt.Errorf("unexpected %q", fs.Arg(0)))
	}
	if len(exclude) == 0 {
		exclude = domains{"helix-db.com"}
	}
	from, err := time.Parse(time.DateOnly, *since)
	if err != nil {
		return refused(fmt.Errorf("--since %q: a date, YYYY-MM-DD", *since))
	}
	o := prodsample.Options{Since: from, Limit: *limit, PerWorkspace: *perWorkspace, Seed: *seed, ExcludeDomains: exclude}
	if err := o.Check(); err != nil {
		return refused(err)
	}
	sink, err := sinkFor(ctx, *out)
	if err != nil {
		return refused(err)
	}
	dsn := getenv(sampleDSNEnv)
	if dsn == "" {
		return refused(fmt.Errorf("set %s", sampleDSNEnv))
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return refused(err)
	}
	defer func() { _ = db.Close() }()
	set, err := flow(ctx, db, o)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "foundry-evals sample:", err)
		return exitUnscored
	}
	if err := writeSet(ctx, sink, args[0], set, o); err != nil {
		_, _ = fmt.Fprintln(stderr, "foundry-evals sample:", err)
		return exitUnscored
	}
	_, _ = fmt.Fprintf(stdout, "%s: read %d, wrote %d cases and %d to label to %s\n",
		args[0], set.Read, len(set.Cases), len(set.ToLabel), sink.where(args[0]))
	return exitOK
}

// writeSet writes a flow's set: cases.json, to-label.jsonl and summary.json,
// whose counts hold no customer text.
func writeSet(ctx context.Context, sink sink, flow string, set prodsample.Set, o prodsample.Options) error {
	cases := set.Cases
	if cases == nil {
		cases = []prodsample.Case{}
	}
	raw, err := json.MarshalIndent(cases, "", " ")
	if err != nil {
		return err
	}
	var rows bytes.Buffer
	for _, r := range set.ToLabel {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		rows.Write(line)
		rows.WriteByte('\n')
	}
	summary, err := json.MarshalIndent(map[string]any{
		"flow": flow, "read": set.Read, "cases": len(set.Cases), "to_label": len(set.ToLabel),
		"skipped": set.Skipped, "since": o.Since.Format(time.DateOnly), "seed": o.Seed,
		"limit": o.Limit, "per_workspace": o.PerWorkspace, "exclude_domains": o.ExcludeDomains,
	}, "", " ")
	if err != nil {
		return err
	}
	for name, data := range map[string][]byte{"cases.json": raw, "to-label.jsonl": rows.Bytes(), "summary.json": summary} {
		if err := sink.put(ctx, flow+"/"+name, data); err != nil {
			return err
		}
	}
	return nil
}

// sink is where a sample is written.
type sink interface {
	put(ctx context.Context, name string, data []byte) error
	where(flow string) string
}

// sinkFor is a directory, or an S3 prefix for s3://BUCKET/PREFIX, whose
// objects are written encrypted with the bucket's key.
func sinkFor(ctx context.Context, out string) (sink, error) {
	if out == "" {
		return nil, errors.New("--out is required")
	}
	rest, ok := strings.CutPrefix(out, "s3://")
	if !ok {
		return dirSink(out), nil
	}
	bucket, prefix, _ := strings.Cut(rest, "/")
	if bucket == "" {
		return nil, fmt.Errorf("--out %q: s3://BUCKET/PREFIX", out)
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	return s3Sink{client: s3.NewFromConfig(cfg), bucket: bucket, prefix: strings.Trim(prefix, "/")}, nil
}

type dirSink string

func (d dirSink) put(_ context.Context, name string, data []byte) error {
	path := filepath.Join(string(d), filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func (d dirSink) where(flow string) string { return filepath.Join(string(d), flow) }

type s3Sink struct {
	client         *s3.Client
	bucket, prefix string
}

func (s s3Sink) key(name string) string {
	if s.prefix == "" {
		return name
	}
	return s.prefix + "/" + name
}

func (s s3Sink) put(ctx context.Context, name string, data []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(s.key(name)), Body: bytes.NewReader(data),
		ContentType: aws.String("application/json"), ServerSideEncryption: s3types.ServerSideEncryptionAwsKms,
	})
	return err
}

func (s s3Sink) where(flow string) string { return "s3://" + s.bucket + "/" + s.key(flow) + "/" }

// runMergeLabels joins a flow's to-label.jsonl with a person's labels into a
// cases file eval loads.
func runMergeLabels(args []string, stdout, stderr io.Writer) int {
	refused := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "foundry-evals merge-labels: %v\n\n"+sampleUsage, err, strings.Join(prodsample.FlowNames(), ", "))
		return exitRefused
	}
	if len(args) == 0 {
		return refused(errors.New("name an eval"))
	}
	e, ok := registry[args[0]]
	if !ok {
		return refused(fmt.Errorf("no eval %q (foundry-evals list)", args[0]))
	}
	fs := flag.NewFlagSet("merge-labels", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	toLabel := fs.String("to-label", "", "")
	labels := fs.String("labels", "", "")
	out := fs.String("out", "", "")
	if err := fs.Parse(args[1:]); err != nil {
		return refused(err)
	}
	if *toLabel == "" || *labels == "" || *out == "" || fs.NArg() > 0 {
		return refused(errors.New("--to-label, --labels and --out are required"))
	}
	var rows []prodsample.Row
	if err := readLines(*toLabel, &rows); err != nil {
		return refused(err)
	}
	var golds []prodsample.Label
	if err := readLines(*labels, &golds); err != nil {
		return refused(err)
	}
	cases, err := prodsample.MergeLabels(rows, golds)
	if err != nil {
		return refused(err)
	}
	raw, err := json.MarshalIndent(cases, "", " ")
	if err != nil {
		return refused(err)
	}
	if _, err := e.Load(raw); err != nil {
		return refused(fmt.Errorf("%s doesn't load the merged cases: %w", args[0], err))
	}
	if err := os.WriteFile(*out, raw, 0o600); err != nil {
		return refused(err)
	}
	_, _ = fmt.Fprintf(stdout, "wrote %d cases to %s (%d rows unlabelled)\n", len(cases), *out, len(rows)-len(cases))
	return exitOK
}

// readLines reads a JSON Lines file into a slice, refusing a line that isn't
// one value of its type.
func readLines[T any](path string, into *[]T) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		d := json.NewDecoder(bytes.NewReader(line))
		d.DisallowUnknownFields()
		var v T
		if err := d.Decode(&v); err != nil {
			return fmt.Errorf("%s line %d: %w", path, n, err)
		}
		*into = append(*into, v)
	}
	return sc.Err()
}
