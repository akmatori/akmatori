package adapters

import (
	"testing"

	"github.com/akmatori/akmatori/internal/database"
)

func TestDatadogAdapter_ParsePayload_TimestampForms(t *testing.T) {
	tests := []struct {
		name     string
		fields   string
		wantDate int64
	}{
		{"numbers", `"date": 1705315800000, "last_updated": 1705315900000`, 1705315800000},
		{"quoted numeric strings", `"date": "1705315800000", "last_updated": "1705315900000"`, 1705315800000},
		{"empty strings", `"date": "", "last_updated": ""`, 0},
		{"null", `"date": null, "last_updated": null`, 0},
		{"exponent form", `"date": 1.7053158e12`, 1705315800000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adapter := NewDatadogAdapter()
			body := []byte(`{"id": "1", "title": "CPU high", "alert_type": "error", "alert_id": "42", ` + tt.fields + `}`)

			got, err := adapter.ParsePayload(body, &database.AlertSourceInstance{})
			if err != nil {
				t.Fatalf("ParsePayload() error = %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("got %d alerts, want 1", len(got))
			}
			if got[0].AlertName != "CPU high" {
				t.Errorf("AlertName = %q, want %q", got[0].AlertName, "CPU high")
			}
			if date, _ := got[0].RawPayload["date"].(int64); date != tt.wantDate {
				t.Errorf("raw date = %v, want %d", got[0].RawPayload["date"], tt.wantDate)
			}
		})
	}
}

func TestDatadogAdapter_ParsePayload_RejectsNonNumericTimestamp(t *testing.T) {
	for _, field := range []string{`"date": "$DATE"`, `"date": "yesterday"`, `"last_updated": 12.5`, `"date": true`} {
		adapter := NewDatadogAdapter()
		body := []byte(`{"title": "CPU high", ` + field + `}`)
		if _, err := adapter.ParsePayload(body, &database.AlertSourceInstance{}); err == nil {
			t.Errorf("ParsePayload(%s) error = nil, want an error", field)
		}
	}
}
