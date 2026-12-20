package main

import (
	"context"
	"fmt"
	"log"

	"energy-utility/internal/config"
	"energy-utility/internal/store"
	"energy-utility/internal/tariff/axle"
)

func fetchAxle(ctx context.Context, cfg *config.Config, s3 store.Store) error {
	if cfg.Axle.SiteID == "" {
		return fmt.Errorf("axle.site_id is required")
	}
	client := axle.New(cfg.Axle.BaseURL, cfg.Axle.Username, cfg.Axle.Password, cfg.Axle.SiteID)

	bal, err := client.FetchBalance(ctx)
	if err != nil {
		return fmt.Errorf("fetch balance: %w", err)
	}
	if err := s3.PutJSON(ctx, axle.BalanceKey, bal); err != nil {
		return fmt.Errorf("store balance: %w", err)
	}
	log.Printf("axle: balance %d pence, total earnings %d pence", bal.CurrentBalancePence, bal.TotalEarningsPence)

	tx, err := client.FetchTransactions(ctx)
	if err != nil {
		return fmt.Errorf("fetch transactions: %w", err)
	}
	if err := s3.PutJSON(ctx, axle.TransactionsKey, tx); err != nil {
		return fmt.Errorf("store transactions: %w", err)
	}
	log.Printf("axle: %d transactions", len(tx.Transactions))
	return nil
}