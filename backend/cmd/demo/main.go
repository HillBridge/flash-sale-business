package main

import (
	"context"
	"log"
	"os"
	"time"

	"flash-sale/backend/internal/database"
)

func main() {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is required")
	}
	db, err := database.Open(url)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Idempotent bootstrap: existing events and inventory are never overwritten.
	_, err = db.ExecContext(ctx, `WITH event AS (
		INSERT INTO flash_sale.sale_events (id, product_name, price_fen, starts_at, ends_at, status)
		VALUES ('flash-demo', '限时抢购 · 演示商品', 9900, now() - interval '1 minute', now() + interval '30 days', 'published')
		ON CONFLICT (id) DO NOTHING RETURNING id
	) INSERT INTO flash_sale.inventories (event_id, initial_quantity, available_quantity) SELECT id, 100, 100 FROM event`)
	if err != nil {
		log.Fatal(err)
	}
	log.Print("demo event ready (existing data preserved)")
}
