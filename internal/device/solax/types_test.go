package solax

import (
	"encoding/json"
	"math"
	"testing"
)

func TestDataPointUnmarshalNull(t *testing.T) {
	data := `{"xais":"12:00","yais":null}`
	var dp DataPoint
	if err := json.Unmarshal([]byte(data), &dp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if dp.Xais != "12:00" {
		t.Errorf("Xais = %q, want 12:00", dp.Xais)
	}
	if dp.Yais != nil {
		t.Errorf("Yais = %v, want nil", dp.Yais)
	}
}

func TestDataPointUnmarshalNumber(t *testing.T) {
	data := `{"xais":"12:00","yais":1.5}`
	var dp DataPoint
	if err := json.Unmarshal([]byte(data), &dp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if *dp.Yais != 1.5 {
		t.Errorf("Yais = %v, want 1.5", *dp.Yais)
	}
}

func TestDataPointUnmarshalQuotedNumber(t *testing.T) {
	data := `{"xais":"12:00","yais":"2.75"}`
	var dp DataPoint
	if err := json.Unmarshal([]byte(data), &dp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if *dp.Yais != 2.75 {
		t.Errorf("Yais = %v, want 2.75", *dp.Yais)
	}
}

func TestDataPointUnmarshalEmptyString(t *testing.T) {
	data := `{"xais":"12:00","yais":""}`
	var dp DataPoint
	if err := json.Unmarshal([]byte(data), &dp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if dp.Yais != nil {
		t.Errorf("Yais = %v, want nil for empty string", dp.Yais)
	}
}

func TestDataPointUnmarshalZero(t *testing.T) {
	data := `{"xais":"12:00","yais":0}`
	var dp DataPoint
	if err := json.Unmarshal([]byte(data), &dp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if dp.Yais == nil {
		t.Fatal("Yais should not be nil for zero")
	}
	if *dp.Yais != 0 {
		t.Errorf("Yais = %v, want 0", *dp.Yais)
	}
}

func TestParseRawBasic(t *testing.T) {
	pv := func(v float64) *float64 { return &v }
	raw := &Raw{
		Yield: struct {
			TotalYield float64 `json:"totalYield"`
			Load       float64 `json:"load"`
			Grid       float64 `json:"grid"`
			Battery    float64 `json:"battery"`
		}{
			TotalYield: 12.5,
		},
		Consumed: struct {
			TotalConsumed float64 `json:"totalConsumed"`
			Grid          float64 `json:"grid"`
			Battery       float64 `json:"battery"`
		}{
			TotalConsumed: 20.0, // household load
			Grid:          5.0,  // grid-to-load (NOT total import)
		},
		ChargeYield:    3.2,
		DisChargeYield: 1.8,
		FeedInEnergy:   4.1,
		ConsumeEnergy:  12.0, // total grid import
		Records: struct {
			PVPower      []DataPoint `json:"pvPower"`
			LoadPower    []DataPoint `json:"loadPower"`
			BatteryPower []DataPoint `json:"batteryPower"`
			BatterySoC   []DataPoint `json:"batterySoc"`
			FeedInPower  []DataPoint `json:"feedInPower"`
		}{
			// No PV records: TotalYield falls back to the API daily total.
			LoadPower:    []DataPoint{{Xais: "12:00", Yais: pv(2.0)}},
			BatteryPower: []DataPoint{{Xais: "12:00", Yais: pv(0.5)}},
			BatterySoC:   []DataPoint{{Xais: "12:00", Yais: pv(80.0)}},
			FeedInPower:  []DataPoint{{Xais: "12:00", Yais: nil}},
		},
	}

	rec := ParseRaw(raw, "2025-04-15")

	if rec.Date != "2025-04-15" {
		t.Errorf("Date = %q, want 2025-04-15", rec.Date)
	}
	if rec.TotalYield != 12.5 {
		t.Errorf("TotalYield = %v, want 12.5 (fallback to API total when no PV records)", rec.TotalYield)
	}
	if rec.FeedIn != 4.1 {
		t.Errorf("FeedIn = %v, want 4.1", rec.FeedIn)
	}
	// GridImport is total grid import (ConsumeEnergy), not Consumed.Grid.
	if rec.GridImport != 12.0 {
		t.Errorf("GridImport = %v, want 12.0 (ConsumeEnergy)", rec.GridImport)
	}
	if rec.BatteryCharge != 3.2 {
		t.Errorf("BatteryCharge = %v, want 3.2", rec.BatteryCharge)
	}
	if rec.BatteryDischarge != 1.8 {
		t.Errorf("BatteryDischarge = %v, want 1.8", rec.BatteryDischarge)
	}
	// TotalLoad is household load (Consumed.TotalConsumed), not ConsumeEnergy.
	if rec.TotalLoad != 20.0 {
		t.Errorf("TotalLoad = %v, want 20.0 (Consumed.TotalConsumed)", rec.TotalLoad)
	}

	if len(rec.LoadPower) != 1 || rec.LoadPower[0] != 2.0 {
		t.Errorf("LoadPower = %v, want [2.0]", rec.LoadPower)
	}
	if len(rec.BatterySoC) != 1 || rec.BatterySoC[0] != 80.0 {
		t.Errorf("BatterySoC = %v, want [80.0]", rec.BatterySoC)
	}
	if len(rec.FeedInPower) != 1 || !math.IsNaN(rec.FeedInPower[0]) {
		t.Errorf("FeedInPower = %v, want [NaN]", rec.FeedInPower)
	}
}

// TestParseRawPVFromRecords verifies PV generation is integrated from the
// pvPower records (watts) in preference to the unreliable yield.totalYield.
func TestParseRawPVFromRecords(t *testing.T) {
	pv := func(v float64) *float64 { return &v }
	// 12 samples of 1000 W over one hour = 1.0 kWh.
	pts := make([]DataPoint, 12)
	for i := range pts {
		pts[i] = DataPoint{Xais: "12:00", Yais: pv(1000.0)}
	}
	raw := &Raw{}
	raw.Yield.TotalYield = 99.0 // decoy: must NOT be used when records exist
	raw.Records.PVPower = pts

	rec := ParseRaw(raw, "2025-12-02")
	if math.Abs(rec.TotalYield-1.0) > 1e-9 {
		t.Errorf("TotalYield = %v, want 1.0 kWh from records", rec.TotalYield)
	}
}

func TestRecordEnergyKWh(t *testing.T) {
	pv := func(v float64) *float64 { return &v }
	// Two valid 1000 W samples + one nil: 2 * 1000 * (5/60) / 1000 = 0.1667 kWh.
	pts := []DataPoint{
		{Xais: "12:00", Yais: pv(1000.0)},
		{Xais: "12:05", Yais: nil},
		{Xais: "12:10", Yais: pv(1000.0)},
	}
	kwh, ok := recordEnergyKWh(pts)
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if want := 2.0 * 1000.0 * (5.0 / 60.0) / 1000.0; math.Abs(kwh-want) > 1e-9 {
		t.Errorf("kwh = %v, want %v", kwh, want)
	}

	if _, ok := recordEnergyKWh([]DataPoint{{Xais: "12:00", Yais: nil}}); ok {
		t.Error("ok = true for all-nil series, want false")
	}
	if _, ok := recordEnergyKWh(nil); ok {
		t.Error("ok = true for empty series, want false")
	}
}
