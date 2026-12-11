package purchase

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrEventNotFound = errors.New("event not found")

type Event struct {
	ID                string    `json:"id"`
	ProductName       string    `json:"product_name"`
	PriceFen          int64     `json:"price_fen"`
	Currency          string    `json:"currency"`
	AvailableQuantity int64     `json:"available_quantity"`
	Status            string    `json:"status"`
	StartsAt          time.Time `json:"starts_at"`
	EndsAt            time.Time `json:"ends_at"`
}

func (s Service) GetEvent(ctx context.Context, id string) (Event, error) {
	var event Event
	err := s.DB.QueryRowContext(ctx, `SELECT e.id, e.product_name, e.price_fen, i.available_quantity, CASE WHEN e.status = 'closed' OR e.ends_at <= statement_timestamp() THEN 'ended' WHEN e.starts_at > statement_timestamp() THEN 'upcoming' ELSE 'active' END, e.starts_at, e.ends_at FROM flash_sale.sale_events e JOIN flash_sale.inventories i ON i.event_id = e.id WHERE e.id = $1 AND e.status IN ('published', 'closed')`, id).Scan(&event.ID, &event.ProductName, &event.PriceFen, &event.AvailableQuantity, &event.Status, &event.StartsAt, &event.EndsAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, ErrEventNotFound
	}
	event.Currency = "CNY"
	return event, err
}
