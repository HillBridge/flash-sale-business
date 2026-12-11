package purchase

import (
	"context"
	"database/sql"
	"errors"
)

var ErrRequestNotFound = errors.New("purchase request not found")

type RequestResult struct {
	EventID string `json:"event_id"`
	Status  string `json:"status"`
	OrderID string `json:"order_id,omitempty"`
}

func (s Service) GetRequest(ctx context.Context, userID, key string) (RequestResult, error) {
	var result RequestResult
	var orderID sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT event_id, status, order_id FROM flash_sale.purchase_requests WHERE user_id = $1 AND idempotency_key = $2`, userID, key).Scan(&result.EventID, &result.Status, &orderID)
	if errors.Is(err, sql.ErrNoRows) {
		return RequestResult{}, ErrRequestNotFound
	}
	if err != nil {
		return RequestResult{}, err
	}
	result.OrderID = orderID.String
	return result, nil
}
