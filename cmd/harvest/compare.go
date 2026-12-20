package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"sort"
	"time"

	"energy-utility/internal/analysis"
	"energy-utility/internal/config"
	"energy-utility/internal/device/solax"
	"energy-utility/internal/store"
	"energy-utility/internal/tariff/axle"
	"energy-utility/internal/tariff/octopus"
)

// compareCmd implements a reusable year-on-year / period comparison report.
// It pulls SolaX records (PV, load, battery, SoC) and Octopus meter data +
// real harvested tariff rates from storage and prints a side-by-side report.
func runCompare(ctx context.Context, cfg *config.Config, s3 store.Store, args []string) {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	days := fs.Int("days", 60, "number of days in the primary window")
	fromStr := fs.String("from", "", "primary window start YYYY-MM-DD (default: last N days)")
	toStr := fs.String("to", "", "primary window end YYYY-MM-DD (default: yesterday)")
	cmpFromStr := fs.String("compare-from", "", "comparison window start YYYY-MM-DD")
	cmpToStr := fs.String("compare-to", "", "comparison window end YYYY-MM-DD")
	region := fs.String("region", "", "DNO region (default from config)")
	fs.Parse(args)

	now := time.Now().UTC()
	end := now.AddDate(0, 0, -1).Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -(*days - 1))
	if *fromStr != "" {
		t, err := time.Parse("2006-01-02", *fromStr)
		if err != nil {
			log.Fatalf("invalid --from: %v", err)
		}
		start = t.UTC()
	}
	if *toStr != "" {
		t, err := time.Parse("2006-01-02", *toStr)
		if err != nil {
			log.Fatalf("invalid --to: %v", err)
		}
		end = t.UTC()
	}
	cmpEnd := end.AddDate(-1, 0, 0)
	cmpStart := start.AddDate(-1, 0, 0)
	if *cmpFromStr != "" {
		t, _ := time.Parse("2006-01-02", *cmpFromStr)
		cmpStart = t.UTC()
	}
	if *cmpToStr != "" {
		t, _ := time.Parse("2006-01-02", *cmpToStr)
		cmpEnd = t.UTC()
	}
	if *region == "" {
		*region = cfg.Octopus.Region
		if *region == "" {
			*region = "E"
		}
	}

	allDays, err := solax.ReadDays(ctx, s3)
	if err != nil {
		log.Fatalf("read solax days: %v", err)
	}
	dayMap := map[string]solax.DayRecord{}
	for _, d := range allDays {
		dayMap[d.Date] = d
	}

	primary := windowDays(start, end)
	comparison := windowDays(cmpStart, cmpEnd)

	s1 := computeEnergy(primary, dayMap)
	s2 := computeEnergy(comparison, dayMap)

	fmt.Printf("Period comparison (records-based SolaX + SMETS2 meter)\n")
	fmt.Printf("Primary:    %s .. %s (%d days)\n", start.Format("2006-01-02"), end.Format("2006-01-02"), len(primary))
	fmt.Printf("Comparison: %s .. %s (%d days)\n", cmpStart.Format("2006-01-02"), cmpEnd.Format("2006-01-02"), len(comparison))
	fmt.Printf("Coverage: primary %d/%d solax days, comparison %d/%d\n\n", s1.solaxDays, len(primary), s2.solaxDays, len(comparison))

	printEnergyTable(s1, s2)
	printTimeBands(primary, comparison, dayMap)
	printSoC(primary, comparison, dayMap)

	// Costs using real harvested tariff rates.
	agreements, _ := octopus.ReadAgreements(ctx, s3)
	var importAg, exportAg []octopus.TariffAgreement
	if len(agreements.Import) > 0 || len(agreements.Export) > 0 {
		importAg, exportAg = agreements.Import, agreements.Export
	}
	resolved, _ := analysis.LoadResolvedRates(ctx, s3, &cfg.Octopus, importAg, exportAg, start, end)

	printCosts(ctx, s3, cfg, *region, primary, comparison, start, end, cmpStart, cmpEnd, importAg, exportAg, resolved)
	printAxle(ctx, s3, start, end, cmpStart, cmpEnd)
}

func filterRates(rates []octopus.HalfHourlyRate, from, to time.Time) []octopus.HalfHourlyRate {
	out := rates[:0:0]
	for _, r := range rates {
		if !r.ValidFrom.Before(from) && r.ValidFrom.Before(to) {
			out = append(out, r)
		}
	}
	return out
}

func filterConsumption(cs []octopus.HalfHourlyConsumption, from, to time.Time) []octopus.HalfHourlyConsumption {
	out := cs[:0:0]
	for _, c := range cs {
		if !c.IntervalStart.Before(from) && c.IntervalStart.Before(to) {
			out = append(out, c)
		}
	}
	return out
}

func windowDays(start, end time.Time) []time.Time {
	var out []time.Time
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		out = append(out, d)
	}
	return out
}

type energyStats struct {
	days, solaxDays                                                          int
	pv, load, gridImport, export, batCharge, batDischarge, offpeakGridCharge float64
	peakKWh, offpeakKWh                                                      float64 // from records not available; filled separately
	minSoC, maxSoC, soc16, soc18, soc20, soc22                               float64
	hitsFloor                                                                int
	loadByHour, pvByHour, impByHour, disByHour, chgByHour                    [24]float64
}

func computeEnergy(days []time.Time, dayMap map[string]solax.DayRecord) energyStats {
	s := energyStats{days: len(days)}
	var minSoCs, maxSoCs, s16, s18, s20, s22 []float64
	for _, d := range days {
		rec, ok := dayMap[d.Format("2006-01-02")]
		if !ok {
			continue
		}
		s.solaxDays++
		s.pv += rec.TotalYield
		s.load += rec.TotalLoad
		s.gridImport += rec.GridImport
		s.export += rec.FeedIn
		s.batCharge += rec.BatteryCharge
		s.batDischarge += rec.BatteryDischarge
		// off-peak grid charging from records (W -> kWh)
		for i, bp := range rec.BatteryPower {
			if math.IsNaN(bp) {
				continue
			}
			hh := i / 12
			mins := hh*60 + (i%12)*5
			if bp > 0 && mins >= 30 && mins < 330 {
				s.offpeakGridCharge += bp / 1000 * 5 / 60
			}
		}
		// hourly
		for i := range rec.LoadPower {
			if i >= len(rec.LoadPower) {
				break
			}
			h := i / 12
			if h >= 24 {
				continue
			}
			lv := rec.LoadPower[i]
			if !math.IsNaN(lv) {
				s.loadByHour[h] += lv * 5 / 60 / 1000
			}
			if i < len(rec.PVPower) {
				pv := rec.PVPower[i]
				if !math.IsNaN(pv) {
					s.pvByHour[h] += pv * 5 / 60 / 1000
				}
			}
			if i < len(rec.BatteryPower) {
				bp := rec.BatteryPower[i]
				if !math.IsNaN(bp) {
					if bp > 0 {
						s.chgByHour[h] += bp * 5 / 60 / 1000
					} else {
						s.disByHour[h] += -bp * 5 / 60 / 1000
					}
				}
			}
			if i < len(rec.FeedInPower) {
				fi := rec.FeedInPower[i]
				if !math.IsNaN(fi) && fi < 0 {
					s.impByHour[h] += -fi * 5 / 60 / 1000
				}
			}
		}
		// SoC stats
		socs := rec.BatterySoC
		var vals []float64
		for _, v := range socs {
			if !math.IsNaN(v) {
				vals = append(vals, v)
			}
		}
		if len(vals) > 0 {
			mn, mx := vals[0], vals[0]
			for _, v := range vals {
				if v < mn {
					mn = v
				}
				if v > mx {
					mx = v
				}
			}
			minSoCs = append(minSoCs, mn)
			maxSoCs = append(maxSoCs, mx)
			if mx >= 99.5 {
				s.hitsFloor++
			}
			// SoC at fixed times (slot index = hour*12)
			at := func(hour int) float64 {
				idx := hour * 12
				if idx < len(socs) && !math.IsNaN(socs[idx]) {
					return socs[idx]
				}
				return math.NaN()
			}
			v16, v18, v20, v22 := at(16), at(18), at(20), at(22)
			if !math.IsNaN(v16) {
				s16 = append(s16, v16)
			}
			if !math.IsNaN(v18) {
				s18 = append(s18, v18)
			}
			if !math.IsNaN(v20) {
				s20 = append(s20, v20)
			}
			if !math.IsNaN(v22) {
				s22 = append(s22, v22)
			}
		}
	}
	avg := func(xs []float64) float64 {
		if len(xs) == 0 {
			return 0
		}
		sum := 0.0
		for _, x := range xs {
			sum += x
		}
		return sum / float64(len(xs))
	}
	s.minSoC = avg(minSoCs)
	s.maxSoC = avg(maxSoCs)
	s.soc16 = avg(s16)
	s.soc18 = avg(s18)
	s.soc20 = avg(s20)
	s.soc22 = avg(s22)
	return s
}

func printEnergyTable(a, b energyStats) {
	fmt.Println("=== Energy (kWh over window) ===")
	fmt.Printf("%-26s %10s %10s %10s %7s\n", "Metric", "Primary", "Compare", "Delta", "%")
	row := func(label string, va, vb float64) {
		d := va - vb
		pct := "n/a"
		if vb != 0 {
			pct = fmt.Sprintf("%+.1f%%", d/vb*100)
		}
		fmt.Printf("%-26s %10.1f %10.1f %+10.1f %7s\n", label, va, vb, d, pct)
	}
	row("Solar generation (PV)", a.pv, b.pv)
	row("Household load", a.load, b.load)
	row("Grid import (inverter)", a.gridImport, b.gridImport)
	row("Grid export (inverter)", a.export, b.export)
	row("Battery charge", a.batCharge, b.batCharge)
	row("Battery discharge", a.batDischarge, b.batDischarge)
	row("Off-peak grid charge", a.offpeakGridCharge, b.offpeakGridCharge)
	fmt.Printf("Solax days: %d vs %d\n\n", a.solaxDays, b.solaxDays)
}

func printTimeBands(primary, comparison []time.Time, dayMap map[string]solax.DayRecord) {
	s1 := computeEnergy(primary, dayMap)
	s2 := computeEnergy(comparison, dayMap)
	fmt.Println("=== Time bands (kWh over window) ===")
	fmt.Printf("%-12s %-14s %9s %9s %9s\n", "Band", "Metric", "Primary", "Compare", "Delta")
	band := func(name string, hours []int, metric string, get func(energyStats, int) float64) {
		va, vb := 0.0, 0.0
		for _, h := range hours {
			va += get(s1, h)
			vb += get(s2, h)
		}
		fmt.Printf("%-12s %-14s %9.0f %9.0f %+9.0f\n", name, metric, va, vb, va-vb)
	}
	hrs := func(r [2]int) []int {
		var out []int
		for i := r[0]; i < r[1]; i++ {
			out = append(out, i)
		}
		return out
	}
	for _, b := range []struct {
		name string
		rng  [2]int
	}{
		{"Overnight", [2]int{0, 6}},
		{"Daytime", [2]int{6, 16}},
		{"Evening", [2]int{16, 24}},
	} {
		hs := hrs(b.rng)
		band(b.name, hs, "load", func(s energyStats, h int) float64 { return s.loadByHour[h] })
		band(b.name, hs, "PV", func(s energyStats, h int) float64 { return s.pvByHour[h] })
		band(b.name, hs, "import", func(s energyStats, h int) float64 { return s.impByHour[h] })
		band(b.name, hs, "bat discharge", func(s energyStats, h int) float64 { return s.disByHour[h] })
		band(b.name, hs, "bat charge", func(s energyStats, h int) float64 { return s.chgByHour[h] })
	}
	fmt.Println()
}

func printSoC(primary, comparison []time.Time, dayMap map[string]solax.DayRecord) {
	s1 := computeEnergy(primary, dayMap)
	s2 := computeEnergy(comparison, dayMap)
	fmt.Println("=== Battery SoC (%) ===")
	fmt.Printf("%-20s %9s %9s\n", "Metric", "Primary", "Compare")
	row := func(label string, a, b float64) {
		fmt.Printf("%-20s %9.1f %9.1f\n", label, a, b)
	}
	row("Daily min (mean)", s1.minSoC, s2.minSoC)
	row("Daily max (mean)", s1.maxSoC, s2.maxSoC)
	row("SoC at 16:00", s1.soc16, s2.soc16)
	row("SoC at 18:00", s1.soc18, s2.soc18)
	row("SoC at 20:00", s1.soc20, s2.soc20)
	row("SoC at 22:00", s1.soc22, s2.soc22)
	fmt.Printf("Days at 100%%: %d/%d vs %d/%d\n\n", s1.hitsFloor, s1.solaxDays, s2.hitsFloor, s2.solaxDays)
}

func printCosts(ctx context.Context, s3 store.Store, cfg *config.Config, region string,
	primary, comparison []time.Time, start, end, cmpStart, cmpEnd time.Time,
	importAg, exportAg []octopus.TariffAgreement, resolved *analysis.ResolvedRates) {
	fmt.Println("=== Costs (GBP, from SMETS2 meter + real tariff rates) ===")
	run := func(days []time.Time, from, to time.Time, res *analysis.ResolvedRates) (analysis.AnalysisResult, float64) {
		filterTo := to.AddDate(0, 0, 1)
		ic, _ := octopus.ReadConsumption(ctx, s3, "import", from, filterTo)
		ec, _ := octopus.ReadConsumption(ctx, s3, "export", from, filterTo)
		ir, _ := octopus.ReadRates(ctx, s3, "import", region, from, filterTo)
		er, _ := octopus.ReadRates(ctx, s3, "export", region, from, filterTo)
		ic = filterConsumption(ic, from, filterTo)
		ec = filterConsumption(ec, from, filterTo)
		ir = filterRates(ir, from, filterTo)
		er = filterRates(er, from, filterTo)
		// agile standing charge: latest from resolved, else 0
		asc := 0.0
		r := analysis.Calculate(analysis.ToTariffRates(ir), analysis.ToTariffRates(er), ic, ec, importAg, exportAg, &cfg.Octopus, asc, res)
		net := 0.0
		for _, d := range r.Days {
			net += d.ActualNet + d.ActualStandingCharge
		}
		return r, net
	}
	r1, net1 := run(primary, start, end, resolved)
	// For comparison window, resolved rates cover primary range only; build separately if available.
	resolved2, _ := analysis.LoadResolvedRates(ctx, s3, &cfg.Octopus, importAg, exportAg, cmpStart, cmpEnd)
	r2, net2 := run(comparison, cmpStart, cmpEnd, resolved2)

	agg := func(r analysis.AnalysisResult) (imp, exp, sc float64) {
		for _, d := range r.Days {
			imp += d.ActualImport
			exp += d.ActualExport
			sc += d.ActualStandingCharge
		}
		return
	}
	i1, e1, s1c := agg(r1)
	i2, e2, s2c := agg(r2)
	fmt.Printf("%-24s %10s %10s %10s\n", "Metric", "Primary", "Compare", "Delta")
	fmt.Printf("%-24s %10.2f %10.2f %+10.2f\n", "Import cost (£)", i1/100, i2/100, (i1-i2)/100)
	fmt.Printf("%-24s %10.2f %10.2f %+10.2f\n", "Export revenue (£)", e1/100, e2/100, (e1-e2)/100)
	fmt.Printf("%-24s %10.2f %10.2f %+10.2f\n", "Standing (£)", s1c/100, s2c/100, (s1c-s2c)/100)
	fmt.Printf("%-24s %10.2f %10.2f %+10.2f\n", "NET (£)", net1/100, net2/100, (net1-net2)/100)
	if len(r1.Days) > 0 {
		fmt.Printf("Per day: £%.2f vs £%.2f\n", net1/100/float64(len(r1.Days)), net2/100/float64(len(r2.Days)))
	}
	fmt.Printf("Days with data: %d vs %d\n\n", len(r1.Days), len(r2.Days))

	// Tariff rates actually used (from resolved, else config fallback).
	fmt.Println("=== Tariff rates used (primary window) ===")
	if resolved != nil {
		// sample a few slots
		shown := map[float64]bool{}
		for _, v := range resolved.ActualImport {
			shown[v] = true
		}
		var rates []float64
		for v := range shown {
			rates = append(rates, v)
		}
		sort.Float64s(rates)
		fmt.Printf("Actual import rates seen (p/kWh): %v\n", rates)
		gshown := map[float64]bool{}
		for _, v := range resolved.GoImport {
			gshown[v] = true
		}
		var grates []float64
		for v := range gshown {
			grates = append(grates, v)
		}
		sort.Float64s(grates)
		fmt.Printf("Go import rates seen (p/kWh):     %v\n", grates)
	}
	fmt.Println()
}

func printAxle(ctx context.Context, s3 store.Store, start, end, cmpStart, cmpEnd time.Time) {
	if ev, err := axle.ReadEvent(ctx, s3); err == nil && ev != nil {
		fmt.Println("=== Axle VPP next event ===")
		fmt.Printf("  %s -> %s  (%s)\n", ev.StartTime, ev.EndTime, ev.ImportExport)
		fmt.Println()
	}
	tx, err := axle.ReadTransactions(ctx, s3)
	if err != nil {
		fmt.Println("=== Axle VPP events & rewards ===")
		fmt.Println("(no Axle data stored; run `harvest fetch-axle`)")
		fmt.Println()
		return
	}
	type agg struct {
		events int
		flex   float64
		credit int
	}
	aggWindow := func(from, to time.Time) agg {
		var a agg
		for _, t := range tx.Transactions {
			st, err := time.Parse(time.RFC3339, t.StartTime)
			if err != nil {
				continue
			}
			if st.Before(from) || !st.Before(to.AddDate(0, 0, 1)) {
				continue
			}
			a.events++
			a.flex += t.FlexKWh
			a.credit += t.CreditPence
		}
		return a
	}
	a1 := aggWindow(start, end)
	a2 := aggWindow(cmpStart, cmpEnd)
	fmt.Println("=== Axle VPP events & rewards ===")
	fmt.Printf("%-24s %10s %10s %10s\n", "Metric", "Primary", "Compare", "Delta")
	fmt.Printf("%-24s %10d %10d %+10d\n", "Events", a1.events, a2.events, a1.events-a2.events)
	fmt.Printf("%-24s %10.1f %10.1f %+10.1f\n", "Flex (kWh)", a1.flex, a2.flex, a1.flex-a2.flex)
	fmt.Printf("%-24s %10.2f %10.2f %+10.2f\n", "Earnings (£)", float64(a1.credit)/100, float64(a2.credit)/100, float64(a1.credit-a2.credit)/100)
	if bal, berr := axle.ReadBalance(ctx, s3); berr == nil {
		fmt.Printf("Current balance: £%.2f   Total earnings: £%.2f\n", float64(bal.CurrentBalancePence)/100, float64(bal.TotalEarningsPence)/100)
	}
	fmt.Println()
}
