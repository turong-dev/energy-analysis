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
	did := false
	base := cfg.Axle.BaseURL

	if cfg.Axle.Token != "" {
		client := axle.NewWithToken(base, cfg.Axle.Token)
		ev, err := client.FetchEvent(ctx)
		if err != nil {
			return fmt.Errorf("fetch event: %w", err)
		}
		if ev == nil {
			log.Printf("axle: no upcoming event")
		} else {
			if err := s3.PutJSON(ctx, axle.EventKey, ev); err != nil {
				return fmt.Errorf("store event: %w", err)
			}
			log.Printf("axle: next event %s -> %s (%s)", ev.StartTime, ev.EndTime, ev.ImportExport)
		}
		did = true
	}

	if cfg.Axle.SiteID != "" && (cfg.Axle.Username != "" || cfg.Axle.Password != "") {
		client := axle.New(base, cfg.Axle.Username, cfg.Axle.Password, cfg.Axle.SiteID)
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
		did = true
	}

	if !did {
		return fmt.Errorf("axle: configure AXLE_VPP_TOKEN (events) or username/password+site_id (rewards)")
	}
	return nil
}
