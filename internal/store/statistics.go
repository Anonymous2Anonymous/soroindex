package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// Statistics exposes adoption and gap counts from the same database snapshot.
// Anomalies count stored tokens across all indexed code, including old versions.
type Statistics struct {
	Network  string `json:"network"`
	Adoption Totals `json:"adoption"`
	// SAC splits the live Stellar Asset Contracts (adoption.LiveSAC) by
	// the asset they wrap.
	SAC               SACBreakdown   `json:"sac"`
	Anomalies         map[string]int `json:"anomalies"`
	ArchivedContracts int            `json:"archived_contracts"`
	TotalContracts    int            `json:"total_contracts"`
	LastLedger        uint32         `json:"last_ledger"`
	// LastProtocol is the protocol last_ledger closed under; null until a
	// sync batch has recorded one (a seed-only index has none).
	LastProtocol      *uint32        `json:"last_protocol"`
	RulesetVersions   map[int]string `json:"ruleset_versions"`
	ParserVersion     string         `json:"parser_version"`
	QueuedWasmFetches int            `json:"queued_wasm_fetches"`
	// OldestQueuedWasmLedger is the lowest recorded first-failure ledger among
	// queued fetches. It is nil if the queue is empty or any row has no known
	// originating ledger, so the index does not infer a partial ordering.
	OldestQueuedWasmLedger *uint32 `json:"oldest_queued_wasm_ledger"`
}

// TopSACIssuers is how many issuers SACBreakdown ranks.
const TopSACIssuers = 10

// SACBreakdown splits live Stellar Asset Contracts by contracts.sac_asset,
// the asset name the protocol writes in each SAC's METADATA. Native,
// Issued and Unknown add up to adoption.LiveSAC: Unknown counts SACs whose
// name the index did not record (instance storage without METADATA), or
// recorded in neither form, so a gap in the data is reported rather than
// assigned to a bucket.
type SACBreakdown struct {
	Native  int `json:"native"`
	Issued  int `json:"issued"` // CODE:ISSUER
	Unknown int `json:"unknown"`
	// TopIssuers ranks issuers by their live SACs (one per asset code),
	// most first, ties by issuer, at most TopSACIssuers. Empty, never
	// null, when no issued SAC is live.
	TopIssuers []SACIssuer `json:"top_issuers"`
}

// SACIssuer is one issuing account and its number of live SACs.
type SACIssuer struct {
	Issuer    string `json:"issuer"`
	Contracts int    `json:"contracts"`
}

// sacBreakdown reads SACBreakdown in tx, the snapshot Stats reads.
func sacBreakdown(ctx context.Context, tx *sql.Tx) (SACBreakdown, error) {
	b := SACBreakdown{TopIssuers: []SACIssuer{}}
	var live int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(sac_asset = 'native'), 0), COALESCE(sum(sac_asset <> 'native' AND instr(sac_asset, ':') > 1), 0)
		FROM contracts WHERE archived = 0 AND kind = 'sac'`).Scan(&live, &b.Native, &b.Issued); err != nil {
		return b, fmt.Errorf("sac breakdown: %w", err)
	}
	b.Unknown = live - b.Native - b.Issued
	rows, err := tx.QueryContext(ctx, `SELECT substr(sac_asset, instr(sac_asset, ':') + 1) AS issuer, count(*) AS n
		FROM contracts WHERE archived = 0 AND kind = 'sac' AND sac_asset <> 'native' AND instr(sac_asset, ':') > 1
		GROUP BY issuer ORDER BY n DESC, issuer LIMIT ?`, TopSACIssuers)
	if err != nil {
		return b, fmt.Errorf("sac issuers: %w", err)
	}
	for rows.Next() {
		var is SACIssuer
		if err = rows.Scan(&is.Issuer, &is.Contracts); err != nil {
			break
		}
		b.TopIssuers = append(b.TopIssuers, is)
	}
	if err == nil {
		err = rows.Err()
	}
	if cerr := rows.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return b, fmt.Errorf("sac issuers: %w", err)
	}
	return b, nil
}

// Stats reads adoption, anomalies, archival and last sync without RPC or writes.
func (s *Store) Stats(ctx context.Context, network string, rulesets map[int]string) (Statistics, error) {
	d := Statistics{Network: network, Anomalies: map[string]int{}, RulesetVersions: rulesets, ParserVersion: sepmeta.ParserVersion}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return d, err
	}
	defer func() { _ = tx.Rollback() }()
	d.LastLedger, err = readLedger(ctx, tx)
	if err != nil {
		return d, err
	}
	if p, ok, perr := readProtocol(ctx, tx); perr != nil {
		return d, perr
	} else if ok {
		d.LastProtocol = &p
	}
	d.Adoption, err = totals(ctx, tx, rulesets[41], false)
	if err != nil {
		return d, err
	}
	if d.SAC, err = sacBreakdown(ctx, tx); err != nil {
		return d, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(sum(archived),0),count(*) FROM contracts`).Scan(&d.ArchivedContracts, &d.TotalContracts); err != nil {
		return d, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM wasm_fetch_queue`).Scan(&d.QueuedWasmFetches); err != nil {
		return d, err
	}
	var oldest sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT CASE
		WHEN EXISTS (SELECT 1 FROM wasm_fetch_queue WHERE first_failed_ledger IS NULL) THEN NULL
		ELSE (SELECT min(first_failed_ledger) FROM wasm_fetch_queue)
		END`).Scan(&oldest); err != nil {
		return d, err
	}
	if oldest.Valid {
		ledger, ledgerErr := toLedger(oldest.Int64)
		if ledgerErr != nil {
			return d, fmt.Errorf("lowest queued Wasm fetch ledger: %w", ledgerErr)
		}
		if ledger == 0 {
			return d, fmt.Errorf("lowest queued Wasm fetch ledger is zero")
		}
		d.OldestQueuedWasmLedger = &ledger
	}
	rows, err := tx.QueryContext(ctx, `SELECT anomaly,count(*) FROM (SELECT anomaly FROM parse_anomalies UNION ALL SELECT anomaly FROM wasm_claims WHERE anomaly IS NOT NULL) GROUP BY anomaly ORDER BY anomaly`)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var a string
		var n int
		if err = rows.Scan(&a, &n); err != nil {
			break
		}
		d.Anomalies[a] = n
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}
