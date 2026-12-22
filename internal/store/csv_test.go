package store

import (
	"strings"
	"testing"
)

func TestContractCSVRecordFillsEveryColumn(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	tests := []struct {
		name string
		c    ContractSummary
		tier string
		want string
	}{
		{"wasm contract", ContractSummary{ID: "CWASM", Kind: "wasm", WasmHash: &hash}, "declared",
			"CWASM|wasm|" + hash + "|||false|declared"},
		{"sac has no hash or reference", ContractSummary{ID: "CSAC", Kind: "sac"}, "protocol",
			"CSAC|sac||||false|protocol"},
		{"reference keeps owner and tag", ContractSummary{ID: "CREF", Kind: "wasm_ref", WasmHash: &hash, ExecRef: &Reference{Owner: "COWNER", Tag: "v1"}, Archived: true}, "inferred",
			"CREF|wasm_ref|" + hash + "|COWNER|v1|true|inferred"},
		{"unresolved reference and no tier", ContractSummary{ID: "CREF", Kind: "wasm_ref", ExecRef: &Reference{Owner: "COWNER", Tag: "gone"}}, "",
			"CREF|wasm_ref||COWNER|gone|false|"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ContractCSVRecord(tt.c, tt.tier)
			if len(got) != len(ContractCSVHeader()) {
				t.Fatalf("%d fields for %d columns", len(got), len(ContractCSVHeader()))
			}
			if strings.Join(got, "|") != tt.want {
				t.Fatalf("record %q, want %q", strings.Join(got, "|"), tt.want)
			}
		})
	}
}

func TestContractCSVHeaderIsACopy(t *testing.T) {
	h := ContractCSVHeader()
	h[0] = "changed"
	if got := ContractCSVHeader()[0]; got != "contract_id" {
		t.Fatalf("editing a returned header changed the next one: %q", got)
	}
}
