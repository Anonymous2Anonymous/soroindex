package store

import "strconv"

// contractCSVColumns are the columns of a contract listing written as CSV.
// The CLI's query --csv and the API's text/csv listings share them, so a
// file from either has the same header and the same values.
var contractCSVColumns = [...]string{"contract_id", "kind", "wasm_hash", "exec_ref_owner", "exec_ref_tag", "archived", "tier"}

// ContractCSVHeader returns the header row of a contract listing in CSV.
func ContractCSVHeader() []string {
	return append([]string(nil), contractCSVColumns[:]...)
}

// ContractCSVRecord returns c as one row under ContractCSVHeader. A missing
// Wasm hash or executable reference is an empty field. tier is the trust
// tier the listing was filtered by, or "" for a listing that is not by tier.
func ContractCSVRecord(c ContractSummary, tier string) []string {
	hash, owner, tag := "", "", ""
	if c.WasmHash != nil {
		hash = *c.WasmHash
	}
	if c.ExecRef != nil {
		owner, tag = c.ExecRef.Owner, c.ExecRef.Tag
	}
	return []string{c.ID, c.Kind, hash, owner, tag, strconv.FormatBool(c.Archived), tier}
}
