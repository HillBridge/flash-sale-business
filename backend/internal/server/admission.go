package server

import (
	"context"
	"errors"

	"flash-sale/backend/internal/purchase"
)

var ErrPurchaseBusy = errors.New("purchase concurrency limit reached")

type limitedBuyer struct {
	buyer Buyer
	slots chan struct{}
}

// NewLimitedBuyer limits in-flight purchase operations in this process only.
// max must be positive and is validated by configuration.
func NewLimitedBuyer(buyer Buyer, max int) Buyer {
	if max <= 0 {
		panic("purchase concurrency limit must be positive")
	}
	return &limitedBuyer{buyer: buyer, slots: make(chan struct{}, max)}
}

func (b *limitedBuyer) Buy(ctx context.Context, user, event, key string) (purchase.Result, error) {
	if err := ctx.Err(); err != nil {
		return purchase.Result{}, err
	}
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
		return b.buyer.Buy(ctx, user, event, key)
	default:
		return purchase.Result{}, ErrPurchaseBusy
	}
}
