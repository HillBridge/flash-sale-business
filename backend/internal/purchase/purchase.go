// Package purchase reserves inventory and creates an order in one transaction.
package purchase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

var (
	ErrInvalid             = errors.New("invalid purchase request")
	ErrEventUnavailable    = errors.New("event unavailable")
	ErrIdempotencyConflict = errors.New("idempotency key conflicts with another request")
	ErrAlreadyPurchased    = errors.New("user already has an active order")
	ErrGlobalBusy          = errors.New("global purchase concurrency limit reached")
)

type Result struct {
	Status  string
	OrderID string
}

type Service struct{ DB *sql.DB }

// Buy uses one item per request. A stable key must be reused for retries.
func (s Service) Buy(ctx context.Context, userID, eventID, key string) (Result, error) {
	if strings.TrimSpace(userID) == "" || len(userID) > 128 || strings.TrimSpace(eventID) == "" || len(eventID) > 128 || strings.TrimSpace(key) == "" || len(key) > 128 {
		return Result{}, ErrInvalid
	}
	sum := sha256.Sum256([]byte(eventID))
	hash := hex.EncodeToString(sum[:])
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	if err := acquireGlobalSlot(ctx, tx); err != nil {
		return Result{}, err
	}

	// Serialize one user's key across instances, including when no row exists
	// yet. A 64-bit hash collision only causes unrelated keys to wait.
	lockHash := sha256.Sum256([]byte("flash-sale-idempotency:" + strconv.Itoa(len(userID)) + ":" + userID + key))
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(binary.BigEndian.Uint64(lockHash[:8]))); err != nil {
		return Result{}, err
	}
	var savedEvent, savedHash, status string
	var orderID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT event_id, request_hash, status, order_id FROM flash_sale.purchase_requests WHERE user_id = $1 AND idempotency_key = $2 FOR UPDATE`, userID, key).Scan(&savedEvent, &savedHash, &status, &orderID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Result{}, err
	}
	if err == nil {
		if savedEvent != eventID || savedHash != hash {
			return Result{}, ErrIdempotencyConflict
		}
		if status == "completed" || status == "sold_out" {
			if err := tx.Commit(); err != nil {
				return Result{}, err
			}
			return Result{Status: status, OrderID: orderID.String}, nil
		}
	}

	// New requests reference an existing event; retries were resolved above.
	var price int64
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT price_fen, status = 'published' AND starts_at <= statement_timestamp() AND statement_timestamp() < ends_at FROM flash_sale.sale_events WHERE id = $1 FOR SHARE`, eventID).Scan(&price, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrEventUnavailable
	}
	if err != nil {
		return Result{}, err
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO flash_sale.purchase_requests (user_id, idempotency_key, event_id, request_hash, status) VALUES ($1, $2, $3, $4, 'processing') ON CONFLICT (user_id, idempotency_key) DO NOTHING`, userID, key, eventID, hash)
	if err != nil {
		return Result{}, err
	}
	err = tx.QueryRowContext(ctx, `SELECT event_id, request_hash, status, order_id FROM flash_sale.purchase_requests WHERE user_id = $1 AND idempotency_key = $2 FOR UPDATE`, userID, key).Scan(&savedEvent, &savedHash, &status, &orderID)
	if err != nil {
		return Result{}, err
	}
	if savedEvent != eventID || savedHash != hash {
		return Result{}, ErrIdempotencyConflict
	}
	if status == "completed" || status == "sold_out" {
		if err := tx.Commit(); err != nil {
			return Result{}, err
		}
		return Result{Status: status, OrderID: orderID.String}, nil
	}
	if !active {
		return Result{}, ErrEventUnavailable
	}

	res, err := tx.ExecContext(ctx, `UPDATE flash_sale.inventories SET available_quantity = available_quantity - 1, reserved_quantity = reserved_quantity + 1 WHERE event_id = $1 AND available_quantity > 0`, eventID)
	if err != nil {
		return Result{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Result{}, err
	}
	if n == 0 {
		// Missing inventory is a configuration error, not a sold-out event.
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM flash_sale.inventories WHERE event_id = $1)`, eventID).Scan(&exists); err != nil {
			return Result{}, err
		}
		if !exists {
			return Result{}, fmt.Errorf("event inventory missing")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE flash_sale.purchase_requests SET status = 'sold_out' WHERE user_id = $1 AND idempotency_key = $2`, userID, key); err != nil {
			return Result{}, err
		}
		if err := tx.Commit(); err != nil {
			return Result{}, err
		}
		return Result{Status: "sold_out"}, nil
	}
	id, err := newID()
	if err != nil {
		return Result{}, err
	}
	var createdID string
	err = tx.QueryRowContext(ctx, `INSERT INTO flash_sale.orders (id, event_id, user_id, status, amount_fen, currency, created_at, expires_at) VALUES ($1, $2, $3, 'pending_payment', $4, 'CNY', statement_timestamp(), statement_timestamp() + interval '15 minutes') ON CONFLICT (event_id, user_id) WHERE status IN ('pending_payment', 'paid', 'payment_review') DO NOTHING RETURNING id`, id, eventID, userID, price).Scan(&createdID)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrAlreadyPurchased
	}
	if err != nil {
		return Result{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO flash_sale.inventory_movements (order_id, action) VALUES ($1, 'reserve')`, id); err != nil {
		return Result{}, fmt.Errorf("record inventory reservation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE flash_sale.purchase_requests SET status = 'completed', order_id = $3 WHERE user_id = $1 AND idempotency_key = $2`, userID, key, id); err != nil {
		return Result{}, err
	}
	if err := tx.Commit(); err != nil {
		return Result{}, fmt.Errorf("commit result uncertain: %w", err)
	}
	return Result{Status: "completed", OrderID: id}, nil
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
