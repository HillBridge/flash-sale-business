// Package reconciliation compares current inventory with a baseline and
// subsequent application movements. It never modifies inventory.
package reconciliation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

type Quantities struct {
	Available int64 `json:"available"`
	Reserved  int64 `json:"reserved"`
	Confirmed int64 `json:"confirmed"`
}

type Baseline struct {
	Quantities
	ThroughMovementID int64     `json:"through_movement_id"`
	CreatedAt         time.Time `json:"created_at"`
}

type Movements struct {
	Reserved  int64 `json:"reserve"`
	Confirmed int64 `json:"confirm"`
	Released  int64 `json:"release"`
}

type Item struct {
	EventID             string         `json:"event_id"`
	Status              string         `json:"status"`
	Actual              Quantities     `json:"actual"`
	Baseline            *Baseline      `json:"baseline"`
	Movements           Movements      `json:"movements_after_baseline"`
	OrderIssues         int64          `json:"order_issues"`
	OrderIssueSamples   []OrderIssue   `json:"order_issue_samples"`
	ReceiptIssues       int64          `json:"local_receipt_issues"`
	ReceiptIssueSamples []ReceiptIssue `json:"local_receipt_issue_samples"`
	Expected            *Quantities    `json:"expected"`
}

type OrderIssue struct {
	OrderID string `json:"order_id"`
	Reason  string `json:"reason"`
}

type ReceiptIssue struct {
	OrderID   string `json:"order_id"`
	ReceiptID string `json:"receipt_id"`
	Reason    string `json:"reason"`
}

type Report struct {
	ObservedAt time.Time `json:"observed_at"`
	Total      int       `json:"total"`
	Issues     int       `json:"issues"`
	Items      []Item    `json:"items"`
}

// Inventory evaluates all requested events in one SQL statement, so inventory,
// baselines and movements come from one PostgreSQL statement snapshot.
func Inventory(ctx context.Context, db *sql.DB, eventID string) (Report, error) {
	rows, err := db.QueryContext(ctx, `WITH per_order AS (
		SELECT o.event_id, o.id, o.status,
		  count(*) FILTER (WHERE m.action='reserve') AS reserves,
		  count(*) FILTER (WHERE m.action='confirm') AS confirms,
		  count(*) FILTER (WHERE m.action='release') AS releases,
		  min(m.id) FILTER (WHERE m.action='reserve') AS reserve_id,
		  min(m.id) FILTER (WHERE m.action='confirm') AS confirm_id,
		  min(m.id) FILTER (WHERE m.action='release') AS release_id
		FROM flash_sale.orders o
		JOIN flash_sale.inventory_baselines b ON b.event_id=o.event_id
		JOIN flash_sale.inventory_movements m ON m.order_id=o.id AND m.id>b.through_movement_id
		WHERE ($1::text = '' OR o.event_id=$1)
		GROUP BY o.event_id, o.id, o.status
	), assessed AS (
		SELECT per_order.*,
		CASE
		  WHEN status='payment_review' THEN NULL
		  WHEN confirms > 0 AND releases > 0 THEN 'both_confirm_and_release'
		  WHEN confirms > 0 AND status <> 'paid' THEN 'confirmation_status_mismatch'
		  WHEN releases > 0 AND status <> 'cancelled' THEN 'release_status_mismatch'
		  WHEN reserves > 0 AND status='paid' AND confirms=0 THEN 'missing_confirmation'
		  WHEN reserves > 0 AND status='cancelled' AND releases=0 THEN 'missing_release'
		  WHEN reserve_id IS NOT NULL AND confirm_id IS NOT NULL AND reserve_id > confirm_id THEN 'confirmation_before_reservation'
		  WHEN reserve_id IS NOT NULL AND release_id IS NOT NULL AND reserve_id > release_id THEN 'release_before_reservation'
		  ELSE NULL
		END AS issue_reason
		FROM per_order
	), totals AS (
		SELECT event_id, sum(reserves)::bigint AS reserves, sum(confirms)::bigint AS confirms, sum(releases)::bigint AS releases,
		  count(*) FILTER (WHERE issue_reason IS NOT NULL) AS order_issues
		FROM assessed GROUP BY event_id
	), ranked_issues AS (
		SELECT event_id, id, issue_reason, row_number() OVER (PARTITION BY event_id ORDER BY id) AS position
		FROM assessed WHERE issue_reason IS NOT NULL
	), samples AS (
		SELECT event_id, jsonb_agg(jsonb_build_object('order_id', id, 'reason', issue_reason) ORDER BY id) AS items
		FROM ranked_issues WHERE position <= 20 GROUP BY event_id
	), receipt_assessed AS (
		SELECT o.event_id,o.id AS order_id,r.id AS receipt_id,
		CASE
		  WHEN o.status <> 'paid' THEN 'receipt_order_status_mismatch'
		  WHEN r.amount_fen <> o.amount_fen OR r.currency <> o.currency THEN 'receipt_amount_or_currency_mismatch'
		  ELSE NULL
		END AS issue_reason
		FROM flash_sale.local_payment_receipts r JOIN flash_sale.orders o ON o.id=r.order_id
		WHERE ($1::text = '' OR o.event_id=$1)
	), receipt_totals AS (
		SELECT event_id, count(*) AS issue_count FROM receipt_assessed WHERE issue_reason IS NOT NULL GROUP BY event_id
	), ranked_receipts AS (
		SELECT event_id,order_id,receipt_id,issue_reason,row_number() OVER (PARTITION BY event_id ORDER BY order_id) AS position
		FROM receipt_assessed WHERE issue_reason IS NOT NULL
	), receipt_samples AS (
		SELECT event_id,jsonb_agg(jsonb_build_object('order_id',order_id,'receipt_id',receipt_id,'reason',issue_reason) ORDER BY order_id) AS items
		FROM ranked_receipts WHERE position<=20 GROUP BY event_id
	)
	SELECT statement_timestamp(), i.event_id, i.available_quantity, i.reserved_quantity, i.confirmed_quantity,
		b.available_quantity, b.reserved_quantity, b.confirmed_quantity, b.through_movement_id, b.created_at,
		COALESCE(t.reserves,0), COALESCE(t.confirms,0), COALESCE(t.releases,0), COALESCE(t.order_issues,0), COALESCE(s.items, '[]'::jsonb),
		COALESCE(rt.issue_count,0), COALESCE(rs.items,'[]'::jsonb)
	FROM flash_sale.inventories i
	LEFT JOIN flash_sale.inventory_baselines b ON b.event_id=i.event_id
	LEFT JOIN totals t ON t.event_id=i.event_id
	LEFT JOIN samples s ON s.event_id=i.event_id
	LEFT JOIN receipt_totals rt ON rt.event_id=i.event_id
	LEFT JOIN receipt_samples rs ON rs.event_id=i.event_id
	WHERE ($1::text = '' OR i.event_id=$1)
	ORDER BY i.event_id`, eventID)
	if err != nil {
		return Report{}, fmt.Errorf("query inventory reconciliation: %w", err)
	}
	defer rows.Close()
	report := Report{Items: make([]Item, 0)}
	for rows.Next() {
		var item Item
		var observedAt time.Time
		var available, reserved, confirmed, watermark sql.NullInt64
		var created sql.NullTime
		var samplesJSON []byte
		var receiptSamplesJSON []byte
		if err := rows.Scan(&observedAt, &item.EventID, &item.Actual.Available, &item.Actual.Reserved, &item.Actual.Confirmed, &available, &reserved, &confirmed, &watermark, &created, &item.Movements.Reserved, &item.Movements.Confirmed, &item.Movements.Released, &item.OrderIssues, &samplesJSON, &item.ReceiptIssues, &receiptSamplesJSON); err != nil {
			return Report{}, fmt.Errorf("read inventory reconciliation: %w", err)
		}
		if err := json.Unmarshal(samplesJSON, &item.OrderIssueSamples); err != nil {
			return Report{}, fmt.Errorf("decode order issue samples: %w", err)
		}
		if err := json.Unmarshal(receiptSamplesJSON, &item.ReceiptIssueSamples); err != nil {
			return Report{}, fmt.Errorf("decode local receipt issue samples: %w", err)
		}
		report.ObservedAt = observedAt.UTC()
		if !available.Valid || !reserved.Valid || !confirmed.Valid || !watermark.Valid || !created.Valid {
			item.Status = "missing_baseline"
		} else {
			item.Baseline = &Baseline{Quantities: Quantities{available.Int64, reserved.Int64, confirmed.Int64}, ThroughMovementID: watermark.Int64, CreatedAt: created.Time}
			item.Expected = &Quantities{
				Available: available.Int64 - item.Movements.Reserved + item.Movements.Released,
				Reserved:  reserved.Int64 + item.Movements.Reserved - item.Movements.Confirmed - item.Movements.Released,
				Confirmed: confirmed.Int64 + item.Movements.Confirmed,
			}
			item.Status = "match"
			if *item.Expected != item.Actual || item.OrderIssues > 0 || item.ReceiptIssues > 0 {
				item.Status = "mismatch"
			}
		}
		if item.Status != "match" {
			report.Issues++
		}
		report.Items = append(report.Items, item)
	}
	if err := rows.Err(); err != nil {
		return Report{}, fmt.Errorf("iterate inventory reconciliation: %w", err)
	}
	report.Total = len(report.Items)
	if report.ObservedAt.IsZero() {
		report.ObservedAt = time.Now().UTC()
	}
	return report, nil
}
