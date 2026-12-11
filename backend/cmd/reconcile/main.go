package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"flash-sale/backend/internal/database"
	"flash-sale/backend/internal/reconciliation"
)

func main() { os.Exit(run()) }

func run() int {
	event := flag.String("event", "", "only inspect this event ID")
	issuesOnly := flag.Bool("issues-only", false, "print only events with detected differences")
	flag.Parse()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is required")
		return 1
	}
	db, err := database.Open(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := database.CheckReady(ctx, db); err != nil {
		fmt.Fprintln(os.Stderr, "database not ready:", err)
		return 1
	}
	report, err := reconciliation.Inventory(ctx, db, *event)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *event != "" && report.Total == 0 {
		fmt.Fprintln(os.Stderr, "event inventory not found")
		return 1
	}
	if *issuesOnly {
		items := make([]reconciliation.Item, 0)
		for _, item := range report.Items {
			if item.Status != "match" {
				items = append(items, item)
			}
		}
		report.Items = items
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if report.Issues > 0 {
		return 2
	}
	return 0
}
