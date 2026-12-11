package worker

import (
	"context"
	"log"
	"time"

	"flash-sale/backend/internal/purchase"
)

// RunLocalExpiry runs only in the explicitly enabled local test mode.
func RunLocalExpiry(ctx context.Context, service purchase.Service) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		count, err := service.ExpireBatch(attempt, 100)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Printf("local expiry worker: %v", err)
		}
		if err == nil && count == 100 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
