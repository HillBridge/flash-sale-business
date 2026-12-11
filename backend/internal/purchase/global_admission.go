package purchase

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// globalAdmissionNamespace is reserved for the two-int PostgreSQL advisory
// lock space; the single-bigint idempotency locks use a separate namespace.
const globalAdmissionNamespace int32 = 1179864133

// acquireGlobalSlot must be called inside the purchase transaction. Config is
// held FOR SHARE until completion, so a limit change waits for existing
// purchases to drain before becoming effective. Zero disables the global cap.
func acquireGlobalSlot(ctx context.Context, tx *sql.Tx) error {
	var max int
	if err := tx.QueryRowContext(ctx, `SELECT max_in_flight FROM flash_sale.purchase_admission_config WHERE id=1 FOR SHARE`).Scan(&max); err != nil {
		return fmt.Errorf("read global purchase admission: %w", err)
	}
	if max == 0 {
		return nil
	}
	var slot int
	err := tx.QueryRowContext(ctx, `SELECT slot FROM generate_series(1, $1::integer) AS slots(slot) WHERE pg_try_advisory_xact_lock($2::integer, slot) LIMIT 1`, max, globalAdmissionNamespace).Scan(&slot)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrGlobalBusy
	}
	if err != nil {
		return fmt.Errorf("acquire global purchase slot: %w", err)
	}
	return nil
}
