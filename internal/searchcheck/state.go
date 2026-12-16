package searchcheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// This file persists the outcome of the last check so a front end can answer
// "did the selected backend pass?" without making a network call.
//
// # Why the CLI writes and the UI reads
//
// The check is an operator action, not something a TUI should do on startup:
// reaching out to a search backend from every interface redraw would be slow
// and surprising. So `newsroom search check` runs the probes and records the
// verdict, and the environment panels display what was recorded — including
// when it was recorded, because a check from last week is not evidence about
// today.
//
// The record is deliberately smaller than the Report: it keeps the facts a
// panel needs (provider, verdict, when) and drops the prose. A UI that wants
// the detail should run the check.

// StateName is the workspace state file holding the last check record.
const StateName = "search-check.json"

// Summary is one backend's persisted verdict.
type Summary struct {
	// Name is the provider name.
	Name string `json:"name"`

	// Endpoint is the resolved base URL, already redacted.
	Endpoint string `json:"endpoint,omitempty"`

	// Status is the verdict.
	Status Status `json:"status"`

	// Results is how many results the test query returned.
	Results int `json:"results"`

	// LatencyMS is how long the test query took.
	LatencyMS int64 `json:"latency_ms"`
}

// Passed reports whether this backend can serve a search.
func (s Summary) Passed() bool { return s.Status.Usable() }

// Record is the persisted summary of the last check.
type Record struct {
	// CheckedAt is when the check ran.
	CheckedAt time.Time `json:"checked_at"`

	// Provider is the provider a run would use (the head of the chain).
	Provider string `json:"provider"`

	// Chain lists every configured backend, in order.
	Chain []string `json:"chain,omitempty"`

	// Results holds one summary per configured backend, in order.
	Results []Summary `json:"results"`
}

// OK reports whether at least one configured backend passed.
func (r Record) OK() bool {
	for _, res := range r.Results {
		if res.Passed() {
			return true
		}
	}
	return false
}

// For returns the summary of one named backend.
func (r Record) For(name string) (Summary, bool) {
	for _, res := range r.Results {
		if res.Name == name {
			return res, true
		}
	}
	return Summary{}, false
}

// RecordFrom reduces a Report to what a front end displays. The endpoints
// carried by a Report are already redacted, so no secret can reach the state
// file through this path; the store's sanitizer is a second boundary.
func RecordFrom(report Report, provider string, chain []string) Record {
	rec := Record{
		CheckedAt: report.CheckedAt,
		Provider:  provider,
		Chain:     append([]string(nil), chain...),
		Results:   make([]Summary, 0, len(report.Results)),
	}
	for _, res := range report.Results {
		rec.Results = append(rec.Results, Summary{
			Name:      res.Name,
			Endpoint:  res.Endpoint,
			Status:    res.Status,
			Results:   res.Results,
			LatencyMS: res.LatencyMS,
		})
	}
	return rec
}

// Save writes the record to the workspace. It reports whether the record was
// written: a workspace that is unavailable is not a failure of the check, the
// operator still got the report on their terminal.
func Save(store *workspace.Store, rec Record) (bool, error) {
	if store == nil {
		return false, nil
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return false, fmt.Errorf("encoding search check record: %w", err)
	}
	if _, err := store.SaveState(StateName, append(data, '\n')); err != nil {
		return false, err
	}
	return true, nil
}

// Load reads the last recorded check. It reports false — with no error — when
// nothing has been recorded yet, so a caller can distinguish "never checked"
// from "the state file is unreadable".
func Load(store *workspace.Store) (Record, bool, error) {
	if store == nil {
		return Record{}, false, nil
	}
	data, err := store.LoadState(StateName)
	if err != nil {
		if errors.Is(err, workspace.ErrStateNotFound) {
			return Record{}, false, nil
		}
		return Record{}, false, err
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		// A corrupt record must not break the interface that displays it: the
		// honest answer is "no record", not a crash.
		return Record{}, false, nil
	}
	return rec, true, nil
}
