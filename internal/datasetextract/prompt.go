package datasetextract

import (
	"encoding/json"
	"fmt"
	"strings"
)

// buildUserPrompt renders the extraction request: the topic, the declared
// schema (as its canonical JSON), and the evidence claims/sources the model
// may cite. The schema is the only shape the model may produce — the parser
// refuses anything else.
func buildUserPrompt(in Input) string {
	schemaJSON, err := json.MarshalIndent(in.Schema, "", "  ")
	if err != nil {
		// The contract types are plain data; marshaling cannot realistically
		// fail. Degrade to an explicit marker rather than silently sending a
		// prompt with a missing schema.
		schemaJSON = []byte("{} /* schema marshal failed */")
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Research topic: %s\n\n", in.Topic)

	sb.WriteString("=== EVIDENCE SOURCES ===\n")
	for _, s := range in.Sources {
		fmt.Fprintf(&sb, "- %s", s.ID)
		if strings.TrimSpace(s.Title) != "" {
			fmt.Fprintf(&sb, " (%s)", s.Title)
		}
		if strings.TrimSpace(s.URL) != "" {
			fmt.Fprintf(&sb, " %s", s.URL)
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\n=== EVIDENCE CLAIMS ===\n")
	for _, c := range in.Claims {
		fmt.Fprintf(&sb, "- %s: %s", c.ID, c.Statement)
		if len(c.SourceIDs) > 0 {
			fmt.Fprintf(&sb, " [sources: %s]", strings.Join(c.SourceIDs, ", "))
		}
		if c.Unsupported {
			sb.WriteString(" [UNVERIFIED]")
		}
		sb.WriteString("\n")
	}

	fmt.Fprintf(&sb, "\n=== DATASET SCHEMA ===\n%s\n\n", schemaJSON)
	sb.WriteString("Extract the dataset rows from the evidence above. Reply with ONLY a JSON object of the form:\n")
	sb.WriteString("{\"rows\": [{\"row_id\": \"...\", \"note\": \"...\", \"source_ids\": [\"...\"],\n")
	sb.WriteString(" \"values\": {\"<field_key>\": {\"state\": \"present\", \"value\": <typed value>, \"source_ids\": [\"...\"], \"claim_ids\": [\"...\"], \"note\": \"...\"}}}]}\n")
	sb.WriteString("\n\nRules:\n")
	sb.WriteString("- Every field of the schema must appear in every row. If the evidence does not establish a value, use state \"unknown\" (the evidence could not determine it) or state \"empty\" (the research established there is none). Never invent a value.\n")
	sb.WriteString("- A populated (present) value MUST cite at least one source_ids or claim_ids entry, and every ID cited must appear in the evidence above.\n")
	sb.WriteString("- value types by field type: string -> JSON string; number -> JSON number; bool -> JSON boolean; date -> RFC 3339 or YYYY-MM-DD string; list -> JSON array of {\"state\": \"present\", \"value\": ...} objects; entity -> {\"kind\": \"...\", \"name\": \"...\"}; ref -> {\"kind\": \"source|claim|document\", \"id\": \"...\"}.\n")
	sb.WriteString("- Do not add fields that the schema does not declare.\n")
	return sb.String()
}
