package analysis

import (
	"context"
	"fmt"
	"time"

	"energy-utility/internal/config"
	"energy-utility/internal/store"
	"energy-utility/internal/tariff/octopus"
)

// ResolvedRates holds per-slot unit rates and per-day standing charges derived
// from harvested tariff data (agreements + tariff-rates/*). Nil maps (or a nil
// *ResolvedRates) mean "not available": Calculate falls back to the legacy
// config/agreement-based rates, so behaviour is unchanged when harvested data
// is absent.
type ResolvedRates struct {
	ActualImport   map[time.Time]float64 // UTC slot -> p/kWh
	ActualExport   map[time.Time]float64
	ActualStanding map[string]float64   // YYYY-MM-DD -> p/day

	GoImport   map[time.Time]float64
	GoExport   map[time.Time]float64
	GoStanding map[string]float64
}

// LoadResolvedRates builds a ResolvedRates from harvested tariff data for the
// given date range. Returns nil (no error) when agreements or harvested rates
// are unavailable, so callers can degrade gracefully to config-based rates.
func LoadResolvedRates(ctx context.Context, s3 store.Store, cfg *config.OctopusConfig,
	importAgreements, exportAgreements []octopus.TariffAgreement,
	from, to time.Time) (*ResolvedRates, error) {

	if len(importAgreements) == 0 && len(exportAgreements) == 0 {
		return nil, nil
	}

	// Collect unique tariff codes.
	codes := map[string]bool{}
	for _, a := range importAgreements {
		codes[a.TariffCode] = true
	}
	for _, a := range exportAgreements {
		codes[a.TariffCode] = true
	}

	// Load harvested rates + standing charges per code.
	type rateSet struct {
		periods  []octopus.HalfHourlyRate
		standing []octopus.HalfHourlyRate
	}
	sets := map[string]*rateSet{}
	hasData := false
	for code := range codes {
		periods, err := octopus.ReadTariffRates(ctx, s3, code, from, to)
		if err != nil {
			return nil, fmt.Errorf("read tariff rates %s: %w", code, err)
		}
		standing, err := octopus.ReadTariffStanding(ctx, s3, code, from, to)
		if err != nil {
			return nil, fmt.Errorf("read standing charges %s: %w", code, err)
		}
		sets[code] = &rateSet{periods: periods, standing: standing}
		if len(periods) > 0 {
			hasData = true
		}
	}
	if !hasData {
		return nil, nil
	}

	r := &ResolvedRates{
		ActualImport:   map[time.Time]float64{},
		ActualExport:   map[time.Time]float64{},
		ActualStanding: map[string]float64{},
		GoImport:       map[time.Time]float64{},
		GoExport:       map[time.Time]float64{},
		GoStanding:     map[string]float64{},
	}

	rateAt := func(s *rateSet, t time.Time) (float64, bool) {
		if s == nil {
			return 0, false
		}
		for _, p := range s.periods {
			if t.Before(p.ValidFrom) {
				continue
			}
			if !p.ValidTo.IsZero() && !t.Before(p.ValidTo) {
				continue
			}
			return p.ValueIncVAT, true
		}
		return 0, false
	}
	standingAt := func(s *rateSet, t time.Time) (float64, bool) {
		if s == nil {
			return 0, false
		}
		var best *octopus.HalfHourlyRate
		for i := range s.standing {
			p := &s.standing[i]
			if t.Before(p.ValidFrom) {
				continue
			}
			if !p.ValidTo.IsZero() && !t.Before(p.ValidTo) {
				continue
			}
			if best == nil || p.ValidFrom.After(best.ValidFrom) {
				best = p
			}
		}
		if best == nil {
			return 0, false
		}
		return best.ValueIncVAT, true
	}
	goTariffCodeAt := func(agreements []octopus.TariffAgreement, t time.Time) string {
		if a := octopus.AgreementAt(agreements, t); a != nil && !a.IsAgile() {
			return a.TariffCode
		}
		var best *octopus.TariffAgreement
		for i := range agreements {
			a := &agreements[i]
			if a.IsAgile() || a.ValidFrom.After(t) {
				continue
			}
			if best == nil || a.ValidFrom.After(best.ValidFrom) {
				best = a
			}
		}
		if best != nil {
			return best.TariffCode
		}
		for i := range agreements {
			if !agreements[i].IsAgile() {
				return agreements[i].TariffCode
			}
		}
		return ""
	}

	// Per-slot rates.
	for t := from.UTC().Truncate(30 * time.Minute); !t.After(to.UTC()); t = t.Add(30 * time.Minute) {
		// Actual import
		if a := octopus.AgreementAt(importAgreements, t); a != nil {
			if rate, ok := rateAt(sets[a.TariffCode], t); ok {
				r.ActualImport[t] = rate
			}
		}
		// Actual export
		if a := octopus.AgreementAt(exportAgreements, t); a != nil {
			if rate, ok := rateAt(sets[a.TariffCode], t); ok {
				r.ActualExport[t] = rate
			}
		}
		// Go import
		if code := goTariffCodeAt(importAgreements, t); code != "" {
			if rate, ok := rateAt(sets[code], t); ok {
				r.GoImport[t] = rate
			}
		}
		// Go export
		if code := goTariffCodeAt(exportAgreements, t); code != "" {
			if rate, ok := rateAt(sets[code], t); ok {
				r.GoExport[t] = rate
			}
		}
	}

	// Per-day standing charges.
	for d := from.UTC().Truncate(24 * time.Hour); !d.After(to.UTC()); d = d.AddDate(0, 0, 1) {
		dayStr := d.In(london).Format("2006-01-02")
		noon := d.Add(12 * time.Hour)
		// Actual standing charge (from import tariff)
		if a := octopus.AgreementAt(importAgreements, noon); a != nil {
			if sc, ok := standingAt(sets[a.TariffCode], noon); ok {
				r.ActualStanding[dayStr] = sc
			}
		}
		// Go standing charge
		if code := goTariffCodeAt(importAgreements, noon); code != "" {
			if sc, ok := standingAt(sets[code], noon); ok {
				r.GoStanding[dayStr] = sc
			}
		}
	}
	return r, nil
}
