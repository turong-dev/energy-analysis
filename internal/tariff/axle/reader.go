package axle

import (
	"context"

	"energy-utility/internal/store"
)

const (
	BalanceKey      = "axle/balance.json"
	TransactionsKey = "axle/transactions.json"
	EventKey        = "axle/event.json"
)

func ReadBalance(ctx context.Context, s store.Store) (*BalanceInfoResponse, error) {
	var b BalanceInfoResponse
	if err := s.GetJSON(ctx, BalanceKey, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

func ReadTransactions(ctx context.Context, s store.Store) (*TransactionDataResponse, error) {
	var t TransactionDataResponse
	if err := s.GetJSON(ctx, TransactionsKey, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

func ReadEvent(ctx context.Context, s store.Store) (*HomeAssistantEvent, error) {
	var e HomeAssistantEvent
	if err := s.GetJSON(ctx, EventKey, &e); err != nil {
		return nil, err
	}
	return &e, nil
}
