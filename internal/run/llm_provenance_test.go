package run

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRecordLLMProvenance_FirstEndpointRecordsNoFallback is the common case:
// the endpoint that was configured is the endpoint that answered, and the run
// should not be warned about.
func TestRecordLLMProvenance_FirstEndpointRecordsNoFallback(t *testing.T) {
	m := newTestManifest(t)

	err := m.RecordLLMProvenance(LLMProvenance{
		Provider:   "local",
		Model:      "llama3.1:8b",
		DurationMS: 1200,
		Attempts: []LLMAttempt{
			{Provider: "local", Outcome: LLMAttemptAnswered, DurationMS: 1200},
		},
	}, baseTime)
	require.NoError(t, err)

	require.NotNil(t, m.LLMProvenance)
	assert.Equal(t, "local", m.LLMProvenance.Provider)
	assert.Equal(t, "llama3.1:8b", m.LLMProvenance.Model)
	assert.Equal(t, int64(1200), m.LLMProvenance.DurationMS)
	assert.False(t, m.LLMProvenance.Fallback)
	require.NoError(t, m.Validate())
}

// TestRecordLLMProvenance_FallbackWarnsTheOperator is the reason the record
// exists: an article written by a different model than the one configured is
// something an operator must see without reading the manifest.
func TestRecordLLMProvenance_FallbackWarnsTheOperator(t *testing.T) {
	m := newTestManifest(t)

	err := m.RecordLLMProvenance(LLMProvenance{
		Provider:   "cloud",
		Model:      "gpt-4o-mini",
		DurationMS: 900,
		Fallback:   true,
		Attempts: []LLMAttempt{
			{Provider: "local", Outcome: LLMAttemptFailed, DurationMS: 30000},
			{Provider: "cloud", Outcome: LLMAttemptAnswered, DurationMS: 900},
		},
	}, baseTime)
	require.NoError(t, err)

	require.True(t, m.LLMProvenance.Fallback)
	require.NoError(t, m.Validate())

	var found bool
	for _, w := range m.Warnings {
		if w.Code == "llm.fallback_used" {
			found = true
			assert.Contains(t, w.Message, "cloud")
		}
	}
	assert.True(t, found, "a fallback answer recorded no run warning")
}

// TestRecordLLMProvenance_RejectsASecret covers the credential rule: a
// manifest is copied, diffed and posted, so nothing secret-looking may be
// recorded as a provider, model or attempt.
func TestRecordLLMProvenance_RejectsASecret(t *testing.T) {
	tests := []struct {
		name       string
		provenance LLMProvenance
	}{
		{
			name:       "no answering provider",
			provenance: LLMProvenance{Model: "m"},
		},
		{
			name:       "secret provider",
			provenance: LLMProvenance{Provider: "api_key=sk-live-abcdefghijklmnop"},
		},
		{
			name:       "secret model",
			provenance: LLMProvenance{Provider: "local", Model: "api_key=sk-live-abcdefghijklmnop"},
		},
		{
			name: "unknown outcome",
			provenance: LLMProvenance{
				Provider: "local",
				Attempts: []LLMAttempt{{Provider: "local", Outcome: "maybe"}},
			},
		},
		{
			name: "secret attempt provider",
			provenance: LLMProvenance{
				Provider: "local",
				Attempts: []LLMAttempt{{Provider: "Bearer abcdefghijklmnop", Outcome: LLMAttemptFailed}},
			},
		},
		{
			name:       "negative duration",
			provenance: LLMProvenance{Provider: "local", DurationMS: -1},
		},
		{
			name: "too many attempts",
			provenance: LLMProvenance{
				Provider: "local",
				Attempts: make([]LLMAttempt, maxLLMProvenanceAttempts+1),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestManifest(t)
			err := m.RecordLLMProvenance(tc.provenance, baseTime)
			require.Error(t, err, "a provenance that should be rejected was recorded")
			// A rejected record must not have been written.
			assert.Nil(t, m.LLMProvenance)
		})
	}
}

// TestRecordLLMProvenance_ValidForAnInProgressRun is the difference from
// RecordFinalState: a run that failed halfway still wants to record that its
// text came from the fallback endpoint.
func TestRecordLLMProvenance_ValidForAnInProgressRun(t *testing.T) {
	m := newTestManifest(t)
	require.False(t, m.Status.Terminal())

	err := m.RecordLLMProvenance(LLMProvenance{
		Provider: "local",
		Model:    "llama3.1:8b",
	}, baseTime.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, m.Validate())
}

// TestLLMProvenance_SurvivesRoundTrip proves the record is readable back from
// the persisted manifest, which is the whole point of writing it.
func TestLLMProvenance_SurvivesRoundTrip(t *testing.T) {
	m := newTestManifest(t)
	require.NoError(t, m.RecordLLMProvenance(LLMProvenance{
		Provider:   "cloud",
		Model:      "gpt-4o-mini",
		DurationMS: 750,
		Fallback:   true,
		Attempts: []LLMAttempt{
			{Provider: "local", Outcome: LLMAttemptParked},
			{Provider: "cloud", Outcome: LLMAttemptAnswered, DurationMS: 750},
		},
	}, baseTime))

	data, err := json.Marshal(m)
	require.NoError(t, err)

	var back Manifest
	require.NoError(t, json.Unmarshal(data, &back))
	require.NotNil(t, back.LLMProvenance)
	assert.Equal(t, "cloud", back.LLMProvenance.Provider)
	assert.True(t, back.LLMProvenance.Fallback)
	require.Len(t, back.LLMProvenance.Attempts, 2)
	assert.Equal(t, LLMAttemptParked, back.LLMProvenance.Attempts[0].Outcome)
	assert.NoError(t, back.Validate())
}

// TestLLMProvenance_AbsentByDefault keeps the field optional: a run that never
// reached a writing stage records nothing, and older manifests keep loading.
func TestLLMProvenance_AbsentByDefault(t *testing.T) {
	m := newTestManifest(t)
	assert.Nil(t, m.LLMProvenance)

	data, err := json.Marshal(m)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "llm_provenance")

	var back Manifest
	require.NoError(t, json.Unmarshal(data, &back))
	assert.NoError(t, back.Validate())
}
