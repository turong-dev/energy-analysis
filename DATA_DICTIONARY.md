# Data Dictionary & Analysis Notes

Verified field semantics and gotchas for the energy data. Compiled during the
Dec 2026 year-on-year analysis after several fields were found to be misleading.
**Read this before writing any analysis** — the raw field names do not mean what
they appear to mean.

## SolaX raw daily detail (`solax/raw/YYYY/MM/DD/daily-detail.json`)

Daily totals (kWh). Verified against the 5-minute records and the SMETS2 meter:

| Raw field | Actual meaning | Notes |
|---|---|---|
| `consumed.totalConsumed` | **Household load** | Matches `loadPower` record integration. |
| `consumeEnergy` | **Total grid import** | Includes grid battery charging. Matches `feedInPower` (negative) integration. NOT load. |
| `consumed.grid` | Grid → load only | Excludes grid battery charging. ≈ `consumeEnergy − chargeYield`. |
| `consumed.battery` | Battery → load | |
| `yield.totalYield` | **Unreliable in winter** | Matches PV in summer but is inflated in winter (appears to include battery throughput). Do NOT use for generation. |
| `yield.load` | Load served by PV + battery | Exactly `totalConsumed − consumed.grid`. NOT PV alone. |
| `yield.grid` | PV → grid (export) | |
| `yield.battery` | PV → battery | ~0 in winter (battery is grid-charged at night). |
| `chargeYield` / `disChargeYield` | Battery charge / discharge | Match `batteryPower` record integration. |
| `feedInEnergy` | Grid export (inverter) | Matches `feedInPower` (positive). See export caveat below. |

### The correct mapping (implemented in `internal/device/solax`)

`correctedTotals()` in `reader.go` is the single source of truth, used by both
`ParseRaw` (storage/MCP) and `parseRaw` (live fetch):

- **PV generation** = integrate `records.pvPower` (W → kWh). Falls back to
  `yield.totalYield` only when no PV samples exist.
- **Grid import** = `consumeEnergy`.
- **Household load** = `consumed.totalConsumed`.

Historically `reader.go` mapped `TotalLoad = consumeEnergy` (actually import) and
`GridImport = consumed.grid` (actually grid-to-load), and trusted `totalYield`
for generation. All three were wrong; fixed Dec 2026 with regression tests.

### 5-minute records (`records.*`)

- 288 slots/day (5-min). `xais` = "HH:MM" **local time**; `yais` = value or null.
- **Power records are in WATTS** (`pvPower`, `loadPower`, `batteryPower`,
  `feedInPower`). Energy kWh = Σ W × (5/60) / 1000.
- `batteryPower`: positive = charging, negative = discharging.
- `feedInPower`: positive = export, negative = import.
- `batterySoc`: percent.
- Nulls occur (often evening blocks); they contribute zero to energy totals.
  Interpolate if you need a clean power curve.

### Daily energy balance (sanity check)

```
load ≈ PV − export + battery_discharge + grid_import − battery_charge
```
Closes to ~1.2 kWh/day on real data. Use this to validate any new interpretation.

### Export caveat

Inverter export (`feedInEnergy` / `feedInPower`) reads **much lower** than the
SMETS2 meter export (e.g. ~50 vs ~157 kWh over a winter window). For **billing /
export revenue, always use the Octopus meter export**, not the inverter figure.
The cause of the gap is unconfirmed (measurement point / clipping).

## Octopus data

- `octopus/consumption/{import,export}/YYYY/MM.json` — SMETS2 half-hourly meter
  readings. **This is the billing source of truth** for import/export kWh.
  `interval_start`/`interval_end` are UTC; convert to Europe/London for local
  day/time-band grouping (BST matters in late Oct).
- `octopus/agreements.json` — which tariff applied when (import + export).
- `octopus/tariff-rates/{code}/YYYY/MM.json` — actual unit-rate periods
  (`valid_from`, `valid_to`, `value_inc_vat` p/kWh). Go tariffs have ~2 periods
  per day (peak + off-peak); Agile has half-hourly periods.
- `octopus/tariff-standing/{code}/YYYY/MM.json` — standing-charge periods (p/day).
- `octopus/agile-{import,export}/{region}/YYYY/MM.json` — Agile rates for
  comparison (region E for this account).

Rate/standing periods are bucketed by the **month of `valid_from`**, so a period
starting `2025-09-30T23:00Z` (= 1 Oct BST) lives in `2025/09.json` but applies to
October. Look up by timestamp across months, not by file month alone.

## Tariff gotchas

- **`config.yaml` `go_rates`/`export_rates` drift out of date.** Prefer the
  harvested `tariff-rates` + `agreements`. As of Dec 2026 the config was wrong:
  - Go Var Oct–Dec 2025: actual 28.22p peak / 8.50p off-peak (config said 32.02/9.50).
  - Account switched to **Go Fix 12M** (`GO-FIX-12M-26-03-23`) in Apr 2026;
    from Oct 2026: 30.50p peak / 9.05p off-peak.
  - Export (`OUTGOING-VAR-24-10-26`): **15p until 2026-03-01, then 12p**
    (config claimed the drop was 2025-10-01).
  - Standing charges: Go Var 51.81p/day (Oct–Dec 2025); Go Fix 54.62p/day.
- **Go off-peak window is 00:30–05:30 local.** Everything else is peak.
- **BST timezone bug:** if the inverter clock isn't updated at the BST boundary
  (last Sun of Mar/Oct), its "00:30" charge fires at 23:30 GMT = peak rate. Seen
  Oct–Nov 2026 (fixed ~2 Nov) and Oct 2025 (fixed ~25 Oct). Shows up as 23:00
  charging. Transient, not a structural inefficiency.

## Analysis methodology (what worked)

- **Generation / load / battery:** use the 5-minute records (or corrected daily
  totals). **Costs / import / export:** use the SMETS2 meter + real tariff rates.
- **Attribute by time band**, not just totals. Overnight (00–06) ≈ car charging
  + battery charge; daytime (06–16) ≈ PV + household; evening (16–24) ≈ peak.
  The interesting dynamics hide in the bands.
- **Battery SoC trajectory matters.** The battery hits 100% every night (grid
  charged ~00:30–02:00 at ~7 kW). Less daytime PV + more daytime load drains it
  before the evening peak → evening peak import surges. Track SoC at 16:00/18:00
  and evening battery discharge, not just daily totals.
- **Cost decomposition:** split Δnet into volume effects (at base-year prices)
  and price effects (at current-year volumes), plus standing charge. Reconciles
  exactly to the meter-based net delta.
- The car charging (overnight load) was **flat** YoY; the load increase was
  daytime + evening household. Don't assume the car explains load growth.

## Reproducing the YoY analysis

Scratch scripts from Dec 2026 live in `tmp_yoy/` (`hourly.py` is the definitive
record-based version; `compare.py` does meter-based costs). These are ad-hoc —
a reusable `harvest compare` / `cmd/compare` subcommand is a recommended follow-up
so this is repeatable without rewriting Python each time.
