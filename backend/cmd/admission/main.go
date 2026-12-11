package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"flash-sale/backend/internal/database"
)

type config struct {
	MaxInFlight int       `json:"max_in_flight"`
	Enabled     bool      `json:"enabled"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func main() { os.Exit(run()) }
func run() int {
	set := flag.String("set", "", "set global in-flight purchases from 0 (disabled) to 1000")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		return 1
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		fmt.Fprintln(os.Stderr, "DATABASE_URL is required")
		return 1
	}
	var value int
	var err error
	if *set != "" {
		value, err = strconv.Atoi(*set)
		if err != nil || value < 0 || value > 1000 {
			fmt.Fprintln(os.Stderr, "-set must be between 0 and 1000")
			return 1
		}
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
	var result config
	if *set == "" {
		err = db.QueryRowContext(ctx, `SELECT max_in_flight,updated_at FROM flash_sale.purchase_admission_config WHERE id=1`).Scan(&result.MaxInFlight, &result.UpdatedAt)
	} else {
		err = db.QueryRowContext(ctx, `UPDATE flash_sale.purchase_admission_config SET max_in_flight=$1, updated_at=clock_timestamp() WHERE id=1 RETURNING max_in_flight,updated_at`, value).Scan(&result.MaxInFlight, &result.UpdatedAt)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "global purchase admission:", err)
		return 1
	}
	result.Enabled = result.MaxInFlight > 0
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
