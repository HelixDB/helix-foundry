// Package evals is the contract of Foundry's Go evals: quality evals of the
// backend's own model flows (Founder's titler and routing, review advice,
// company research, suggestions), run by cmd/foundry-evals and scored by
// code, writing the hillclimb files natively.
//
// # An eval
//
// An eval is a package backend/evals/<name> that exports one Eval made
// with Define. It supplies only what is its own:
//
//   - its cases, testdata/cases.json: a JSON array of
//     {"id", "prompt", "tags", "input", "gold"}. ids are path safe and unique
//     whatever their case; tags[0] is the stratum the train/test split is
//     drawn by; input decodes into In and gold into Gold, with no unknown
//     fields;
//   - Run: the case's model calls, made through the llm.Binding it is given,
//     with the flow's production prompt functions, and parsed with its
//     production parsers, so the eval measures production code, not a copy.
//     It may make several calls one after another (research, then a draft);
//   - Grade: pure code, no model calls, scoring Out against Gold as
//     {metric: number} with optional explanations. A metric left out doesn't
//     apply to the case.
//
// Only Grade sees Gold: the model's request can't hold the answer.
//
// What production code refuses (an answer that doesn't parse, a tool not
// called) is part of Out, for Grade to score. Run returns an error only
// when the case couldn't be measured, and the runner records it in
// errors.jsonl, never as a grade. A call that failed for good fails its
// case whatever Run made of it, so production code that folds a provider's
// refusal into a string (llm.CallTool) can't turn it into a zero.
//
// # What the runner owns
//
// Package runner owns everything else: reps and bounded concurrency,
// resume at (case, rep) from an existing results.jsonl (a torn last line is
// run again), retries of a retryable refusal with jittered exponential
// backoff, counted per row, a wall-clock ceiling per case, the tape (package
// tape), the binding (package models), the spend guard (--max-usd, from the
// catalog's prices and each call's usage), the harness hash (this package,
// runner, tape, models, the eval's Sources and the cases file) and the
// files: results.jsonl, errors.jsonl, traces/<id>_rep<k>.json, summary.json
// and progress.txt.
//
// # Registering
//
// cmd/foundry-evals/<name>.go registers the eval and nothing else:
//
//	package main
//
//	import "github.com/helixdb/helix-foundry/backend/evals/titles"
//
//	func init() { register(titles.Eval) }
//
// A test runs the eval end to end on a scripted model with package evaltest.
package evals
