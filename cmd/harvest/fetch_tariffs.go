package main

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"energy-utility/internal/config"
	"energy-utility/internal/registry"
	"energy-utility/internal/store"
	"energy-utility/internal/tariff/octopus"
)

// tariffSpan is the union of agreement periods for a single tariff code.
type tariffSpan struct {
	from      time.Time
	to        *time.Time // nil = ongoing
	direction string
}

// fetchTariffs harvests the account's real tariff history from Octopus:
//   - the agreement history (which tariff applied when) -> octopus/agreements.json
//   - per-tariff unit rates        -> octopus/tariff-rates/{code}/YYYY/MM.json
//   - per-tariff standing charges  -> octopus/tariff-standing/{code}/YYYY/MM.json
//
// This replaces reliance on hardcoded config.yaml go_rates/export_rates, which
// drift out of date when the account switches tariff or Octopus changes prices.
func fetchTariffs(ctx context.Context, cfg *config.Config, s3 store.Store) error {
	if cfg.Octopus.AccountID == "" {
		return fmt.Errorf("octopus account_id not configured (set OCTOPUS_ACCOUNT_ID)")
	}
	client := octopus.NewClient(cfg.Octopus.APIKey)

	imp, exp, err := client.FetchAgreements(ctx, cfg.Octopus.AccountID)
	if err != nil {
		return fmt.Errorf("fetch agreements: %w", err)
	}
	log.Printf("agreements: %d import, %d export", len(imp), len(exp))

	now := time.Now().UTC()
	af := octopus.AgreementsFile{
		Updated: now.Format(time.RFC3339),
		Import:  imp,
		Export:  exp,
	}
	if err := s3.PutJSON(ctx, octopus.AgreementsKey, af); err != nil {
		return fmt.Errorf("store agreements: %w", err)
	}

	// Bucket rate periods by (tariff code, calendar month of valid_from).
	type monthKey struct {
		code  string
		year  int
		month time.Month
	}
	unitBuckets := map[monthKey][]octopus.HalfHourlyRate{}
	standingBuckets := map[monthKey][]octopus.HalfHourlyRate{}
	latestStanding := map[string]octopus.HalfHourlyRate{} // code -> most recent standing period

	// Track the union span and direction of each tariff code for the registry.
	spans := map[string]*tariffSpan{}

	process := func(agreements []octopus.TariffAgreement, direction string) error {
		for _, a := range agreements {
			from := a.ValidFrom
			to := now
			if a.ValidTo != nil {
				to = *a.ValidTo
			}
			// Zero-length agreements (instantaneous tariff switches) cover no
			// time and the API rejects period_from == period_to; skip them.
			if !to.After(from) {
				continue
			}

			sp := spans[a.TariffCode]
			if sp == nil {
				sp = &tariffSpan{from: from, to: a.ValidTo, direction: direction}
				spans[a.TariffCode] = sp
			} else {
				if from.Before(sp.from) {
					sp.from = from
				}
				if a.ValidTo == nil {
					sp.to = nil
				} else if sp.to != nil && a.ValidTo.After(*sp.to) {
					sp.to = a.ValidTo
				}
			}

			units, err := client.FetchRatesByTariff(ctx, a.TariffCode, from, to)
			if err != nil {
				return fmt.Errorf("unit rates for %s: %w", a.TariffCode, err)
			}
			standing, err := client.FetchStandingCharges(ctx, a.TariffCode, from, to)
			if err != nil {
				return fmt.Errorf("standing charges for %s: %w", a.TariffCode, err)
			}
			for _, r := range units {
				k := monthKey{a.TariffCode, r.ValidFrom.Year(), r.ValidFrom.Month()}
				unitBuckets[k] = append(unitBuckets[k], r)
			}
			for _, r := range standing {
				k := monthKey{a.TariffCode, r.ValidFrom.Year(), r.ValidFrom.Month()}
				standingBuckets[k] = append(standingBuckets[k], r)
				if prev, ok := latestStanding[a.TariffCode]; !ok || r.ValidFrom.After(prev.ValidFrom) {
					latestStanding[a.TariffCode] = r
				}
			}
			log.Printf("%s (%s) %s..%s: %d unit rates, %d standing periods",
				a.TariffCode, direction, from.Format("2006-01-02"), to.Format("2006-01-02"), len(units), len(standing))
			time.Sleep(250 * time.Millisecond) // be polite to the API across many agreements
		}
		return nil
	}
	if err := process(imp, "import"); err != nil {
		return err
	}
	if err := process(exp, "export"); err != nil {
		return err
	}

	// Write monthly files (deduped + sorted; overlapping agreements of the same
	// tariff can return identical rate periods).
	writeBuckets := func(prefix string, buckets map[monthKey][]octopus.HalfHourlyRate) error {
		for k, rates := range buckets {
			rates = dedupeRates(rates)
			key := fmt.Sprintf("%s/%s/%d/%02d.json", prefix, k.code, k.year, int(k.month))
			file := octopus.MonthFile[octopus.HalfHourlyRate]{
				Month:   fmt.Sprintf("%d-%02d", k.year, int(k.month)),
				Updated: now.Format(time.RFC3339),
				Data:    rates,
			}
			if err := s3.PutJSON(ctx, key, file); err != nil {
				return fmt.Errorf("store %s: %w", key, err)
			}
		}
		return nil
	}
	if err := writeBuckets("octopus/tariff-rates", unitBuckets); err != nil {
		return err
	}
	if err := writeBuckets("octopus/tariff-standing", standingBuckets); err != nil {
		return err
	}
	log.Printf("stored %d unit-rate and %d standing-charge month files", len(unitBuckets), len(standingBuckets))

	if err := updateTariffRegistryFromAgreements(ctx, s3, spans, latestStanding); err != nil {
		log.Printf("warn: failed to update tariff registry: %v", err)
	}
	return nil
}

// updateTariffRegistryFromAgreements registers each real tariff with a pointer
// to its harvested rate history.
func updateTariffRegistryFromAgreements(ctx context.Context, s3 store.Store, spans map[string]*tariffSpan, latestStanding map[string]octopus.HalfHourlyRate) error {
	reg, err := registry.LoadTariffRegistry(ctx, s3)
	if err != nil {
		return fmt.Errorf("load registry: %w", err)
	}
	for code, sp := range spans {
		entry := registry.TariffEntry{
			ID:        strings.ToLower(code),
			Name:      code,
			Code:      code,
			Type:      classifyTariff(code),
			Direction: sp.direction,
			Provider:  "octopus",
			DataSource: registry.DataSource{
				Type:   "s3",
				Path:   fmt.Sprintf("octopus/tariff-rates/%s/", code),
				Format: "monthly-rates",
			},
			ActiveFrom: sp.from,
			ActiveTo:   sp.to,
		}
		if sc, ok := latestStanding[code]; ok {
			v := sc.ValueIncVAT
			entry.StandingCharge = &v
		}
		reg.AddOrUpdateTariff(entry)
	}
	if err := registry.SaveTariffRegistry(ctx, s3, reg); err != nil {
		return fmt.Errorf("save registry: %w", err)
	}
	log.Printf("tariff registry updated: %d import, %d export tariffs", len(reg.Import), len(reg.Export))
	return nil
}

// dedupeRates sorts rate periods by start time and removes exact duplicates.
func dedupeRates(rates []octopus.HalfHourlyRate) []octopus.HalfHourlyRate {
	sort.Slice(rates, func(i, j int) bool { return rates[i].ValidFrom.Before(rates[j].ValidFrom) })
	out := rates[:0]
	for _, r := range rates {
		if n := len(out); n > 0 {
			p := out[n-1]
			if p.ValidFrom.Equal(r.ValidFrom) && p.ValidTo.Equal(r.ValidTo) && p.ValueIncVAT == r.ValueIncVAT {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// classifyTariff guesses the tariff type from its code.
func classifyTariff(code string) string {
	up := strings.ToUpper(code)
	switch {
	case strings.Contains(up, "AGILE"):
		return "dynamic"
	case strings.Contains(up, "-GO-"):
		return "time_of_use"
	default:
		return "fixed"
	}
}
