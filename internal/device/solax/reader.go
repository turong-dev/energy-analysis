package solax

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"energy-utility/internal/store"
)

// recordEnergyKWh integrates a 5-minute power series (watts) into kWh.
// Missing samples (nil Yais) contribute zero. ok is false when no sample has a
// value, so callers can fall back to a daily total.
func recordEnergyKWh(pts []DataPoint) (kwh float64, ok bool) {
	slotHours := fiveMinutes.Hours()
	for _, p := range pts {
		if p.Yais != nil {
			kwh += *p.Yais * slotHours / 1000.0
			ok = true
		}
	}
	return kwh, ok
}

// correctedTotals returns verified daily totals (PV generation, grid import,
// household load) in kWh. See the Raw struct comments for field semantics.
//
// PV generation is integrated from the pvPower records rather than taken from
// yield.totalYield: the latter matches the records in summer but is inflated in
// winter (it appears to include battery throughput), whereas the records close
// the daily energy balance and agree with the SMETS2 meter year-round.
func correctedTotals(raw *Raw) (pv, gridImport, load float64) {
	pv, ok := recordEnergyKWh(raw.Records.PVPower)
	if !ok {
		pv = raw.Yield.TotalYield
	}
	return pv, raw.ConsumeEnergy, raw.Consumed.TotalConsumed
}

// ParseRaw converts a Raw API response into a DayRecord.
func ParseRaw(raw *Raw, date string) DayRecord {
	toSlice := func(pts []DataPoint) []float64 {
		s := make([]float64, len(pts))
		for i, p := range pts {
			if p.Yais != nil {
				s[i] = *p.Yais
			} else {
				s[i] = math.NaN()
			}
		}
		return s
	}
	pv, gridImport, load := correctedTotals(raw)
	return DayRecord{
		Date:             date,
		TotalYield:       pv,
		FeedIn:           raw.FeedInEnergy,
		GridImport:       gridImport,
		BatteryCharge:    raw.ChargeYield,
		BatteryDischarge: raw.DisChargeYield,
		TotalLoad:        load,
		PVPower:          toSlice(raw.Records.PVPower),
		LoadPower:        toSlice(raw.Records.LoadPower),
		BatteryPower:     toSlice(raw.Records.BatteryPower),
		BatterySoC:       toSlice(raw.Records.BatterySoC),
		FeedInPower:      toSlice(raw.Records.FeedInPower),
	}
}

// ReadDays fetches all available DayRecords from S3, reading concurrently.
// Missing or unreadable days are silently skipped.
func ReadDays(ctx context.Context, s3c store.Store) ([]DayRecord, error) {
	keys, err := s3c.List(ctx, "solax/raw/")
	if err != nil {
		return nil, fmt.Errorf("list solax days: %w", err)
	}

	type result struct {
		day DayRecord
		ok  bool
	}

	sem := make(chan struct{}, 8)
	out := make(chan result)
	var wg sync.WaitGroup

	for _, key := range keys {
		if !strings.HasSuffix(key, "/daily-detail.json") {
			continue
		}
		// key format: solax/raw/YYYY/MM/DD/daily-detail.json
		parts := strings.Split(key, "/")
		if len(parts) != 6 {
			continue
		}
		date := parts[2] + "-" + parts[3] + "-" + parts[4]

		wg.Add(1)
		go func(k, d string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			var raw Raw
			if err := s3c.GetJSON(ctx, k, &raw); err != nil {
				out <- result{}
				return
			}
			out <- result{day: ParseRaw(&raw, d), ok: true}
		}(key, date)
	}

	go func() {
		wg.Wait()
		close(out)
	}()

	var days []DayRecord
	for r := range out {
		if r.ok {
			days = append(days, r.day)
		}
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Date < days[j].Date })
	return days, nil
}
