package octopus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	oe "github.com/danopstech/octopusenergy"
)

const apiBase = "https://api.octopus.energy/v1"

type Client struct {
	oc     *oe.Client
	apiKey string
	http   *http.Client
}

func NewClient(apiKey string) *Client {
	return &Client{
		oc:     oe.NewClient(oe.NewConfig().WithApiKey(apiKey)),
		apiKey: apiKey,
		http:   &http.Client{Timeout: 30 * time.Second},
	}
}

// ---------------------------------------------------------------------------
// Product discovery
// ---------------------------------------------------------------------------

// FindAgileProductAt returns the product code for the Agile product that was
// active at the given time, in the given direction ("IMPORT" or "EXPORT").
// It lists all products without date filtering and matches by available_from/available_to.
func (c *Client) FindAgileProductAt(ctx context.Context, direction string, at time.Time, logger func(string, ...any)) (string, error) {
	direction = strings.ToUpper(direction)

	page, err := c.oc.Product.ListPagesWithContext(ctx, &oe.ProductsListOptions{
		IsVariable: oe.Bool(true),
	})
	if err != nil {
		return "", err
	}

	// Find the most-recently-started Agile product whose window covers `at`.
	best := ""
	var bestFrom time.Time
	for _, p := range page.Results {
		if !strings.Contains(p.Code, "AGILE") {
			continue
		}
		isExport := strings.Contains(p.Code, "OUTGOING")
		if direction == "IMPORT" && isExport {
			continue
		}
		if direction == "EXPORT" && !isExport {
			continue
		}

		// Must have started on or before `at`
		if p.AvailableFrom.After(at) {
			continue
		}
		// If it has ended, must have ended after `at`
		if availTo, ok := p.AvailableTo.(string); ok && availTo != "" {
			t, err := time.Parse(time.RFC3339, availTo)
			if err == nil && !t.After(at) {
				continue
			}
		}

		logger("  candidate Agile product: %s (%s) from %s", p.Code, p.FullName, p.AvailableFrom.Format("2006-01-02"))
		if best == "" || p.AvailableFrom.After(bestFrom) {
			best = p.Code
			bestFrom = p.AvailableFrom
		}
	}

	if best == "" {
		return "", fmt.Errorf("no active Agile %s product found for %s", strings.ToLower(direction), at.Format("2006-01-02"))
	}
	logger("  selected: %s", best)
	return best, nil
}

// GSPRegion returns the single-letter GSP region code for a given MPAN
// by querying the electricity meter point endpoint (e.g. "_H" → "H").
func (c *Client) GSPRegion(ctx context.Context, mpan string) (string, error) {
	out, err := c.oc.MeterPoint.GetWithContext(ctx, &oe.MeterPointGetOptions{MPAN: mpan})
	if err != nil {
		return "", fmt.Errorf("lookup GSP for MPAN %s: %w", mpan, err)
	}
	// API returns "_H" style — strip the leading underscore
	return strings.TrimPrefix(out.GSP, "_"), nil
}

// tariffCodeFor fetches the actual tariff code for a product/region from the
// product details API. We make the call directly rather than via the danopstech
// client, which has a type mismatch bug on the discount fields (int vs float).
func (c *Client) tariffCodeFor(ctx context.Context, productCode, region string, at time.Time) (string, error) {
	url := fmt.Sprintf("%s/products/%s/?tariffs_active_at=%s", apiBase, productCode, at.UTC().Format(time.RFC3339))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	if c.apiKey != "" {
		req.SetBasicAuth(c.apiKey, "")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, body)
	}

	// Minimal struct — only the fields we need. Discount fields use json.Number
	// to avoid the int/float mismatch in the danopstech library.
	var product struct {
		SingleRegisterElectricityTariffs map[string]struct {
			DirectDebitMonthly struct {
				Code string `json:"code"`
			} `json:"direct_debit_monthly"`
		} `json:"single_register_electricity_tariffs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&product); err != nil {
		return "", err
	}

	key := "_" + strings.ToUpper(region)
	tariff, ok := product.SingleRegisterElectricityTariffs[key]
	if !ok {
		keys := make([]string, 0, len(product.SingleRegisterElectricityTariffs))
		for k := range product.SingleRegisterElectricityTariffs {
			keys = append(keys, k)
		}
		return "", fmt.Errorf("no tariff for region %s in product %s (available: %v)", region, productCode, keys)
	}
	return tariff.DirectDebitMonthly.Code, nil
}

// ---------------------------------------------------------------------------
// Agile rates
// ---------------------------------------------------------------------------

// FetchRates returns all half-hourly rates for a product/region between from and to.
// It looks up the actual tariff code from the product details API.
func (c *Client) FetchRates(ctx context.Context, productCode, region string, from, to time.Time) (string, []HalfHourlyRate, error) {
	mid := from.AddDate(0, 0, 14)
	if mid.After(to) {
		mid = from
	}
	tariffCode, err := c.tariffCodeFor(ctx, productCode, region, mid)
	if err != nil {
		return "", nil, fmt.Errorf("get tariff code: %w", err)
	}

	page, err := c.oc.TariffCharge.GetPagesWithContext(ctx, &oe.TariffChargesGetOptions{
		ProductCode: productCode,
		TariffCode:  tariffCode,
		FuelType:    oe.FuelTypeElectricity,
		Rate:        oe.RateStandardUnit,
		PeriodFrom:  oe.Time(from),
		PeriodTo:    oe.Time(to),
	})
	if err != nil {
		return "", nil, err
	}

	rates := make([]HalfHourlyRate, 0, len(page.Results))
	for _, r := range page.Results {
		rates = append(rates, HalfHourlyRate{
			ValidFrom:   r.ValidFrom,
			ValidTo:     r.ValidTo,
			ValueIncVAT: r.ValueIncVat,
		})
	}
	return tariffCode, rates, nil
}

// ---------------------------------------------------------------------------
// Tariff rate history (by exact tariff code)
// ---------------------------------------------------------------------------

// FetchRatesByTariff returns all standard unit-rate periods for an exact tariff
// code between from and to. Unlike FetchRates it does not discover the tariff
// from a product/region — the caller already knows the tariff code (e.g. from
// the account agreement history).
func (c *Client) FetchRatesByTariff(ctx context.Context, tariffCode string, from, to time.Time) ([]HalfHourlyRate, error) {
	return c.fetchChargeSeries(ctx, tariffCode, oe.RateStandardUnit, from, to)
}

// FetchStandingCharges returns standing-charge periods (p/day) for a tariff code
// between from and to.
func (c *Client) FetchStandingCharges(ctx context.Context, tariffCode string, from, to time.Time) ([]HalfHourlyRate, error) {
	return c.fetchChargeSeries(ctx, tariffCode, oe.RateStandingCharge, from, to)
}

func (c *Client) fetchChargeSeries(ctx context.Context, tariffCode string, rate oe.Rate, from, to time.Time) ([]HalfHourlyRate, error) {
	productCode, err := productCodeFromTariff(tariffCode)
	if err != nil {
		return nil, err
	}
	var page *oe.TariffChargesGetOutput
	err = retryTransient(func() error {
		var e error
		page, e = c.oc.TariffCharge.GetPagesWithContext(ctx, &oe.TariffChargesGetOptions{
			ProductCode: productCode,
			TariffCode:  tariffCode,
			FuelType:    oe.FuelTypeElectricity,
			Rate:        rate,
			PeriodFrom:  oe.Time(from),
			PeriodTo:    oe.Time(to),
		})
		return e
	})
	if err != nil {
		return nil, err
	}
	out := make([]HalfHourlyRate, 0, len(page.Results))
	for _, r := range page.Results {
		out = append(out, HalfHourlyRate{
			ValidFrom:   r.ValidFrom,
			ValidTo:     r.ValidTo,
			ValueIncVAT: r.ValueIncVat,
		})
	}
	return out, nil
}

// retryTransient retries fn with backoff. The Octopus API occasionally throttles
// or returns transient errors (the client library surfaces these as an empty
// error string), so a few spaced retries make bulk harvesting reliable.
func retryTransient(fn func() error) error {
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if err = fn(); err == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 750 * time.Millisecond)
	}
	return err
}

// ---------------------------------------------------------------------------
// Account agreements
// ---------------------------------------------------------------------------

// FetchAgreements returns the tariff agreement history for the import and export
// electricity meter points on the given Octopus account.
func (c *Client) FetchAgreements(ctx context.Context, accountID string) (importAgreements, exportAgreements []TariffAgreement, err error) {
	url := fmt.Sprintf("%s/accounts/%s/", apiBase, accountID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	req.SetBasicAuth(c.apiKey, "")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, nil, fmt.Errorf("accounts API HTTP %d: %s", resp.StatusCode, body)
	}

	var account struct {
		Properties []struct {
			ElectricityMeterPoints []struct {
				IsExport   bool `json:"is_export"`
				Agreements []struct {
					TariffCode string     `json:"tariff_code"`
					ValidFrom  time.Time  `json:"valid_from"`
					ValidTo    *time.Time `json:"valid_to"`
				} `json:"agreements"`
			} `json:"electricity_meter_points"`
		} `json:"properties"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&account); err != nil {
		return nil, nil, fmt.Errorf("decode account response: %w", err)
	}

	for _, prop := range account.Properties {
		for _, mp := range prop.ElectricityMeterPoints {
			agreements := make([]TariffAgreement, len(mp.Agreements))
			for i, a := range mp.Agreements {
				agreements[i] = TariffAgreement{
					TariffCode: a.TariffCode,
					ValidFrom:  a.ValidFrom,
					ValidTo:    a.ValidTo,
				}
			}
			if mp.IsExport {
				exportAgreements = append(exportAgreements, agreements...)
			} else {
				importAgreements = append(importAgreements, agreements...)
			}
		}
	}
	return importAgreements, exportAgreements, nil
}

// ---------------------------------------------------------------------------
// Standing charges
// ---------------------------------------------------------------------------

// FetchStandingCharge returns the standing charge in p/day (inc. VAT) for the
// given tariff code, using the most recently valid direct-debit entry.
// tariffCode format: E-1R-AGILE-24-10-01-E → product AGILE-24-10-01
func (c *Client) FetchStandingCharge(ctx context.Context, tariffCode string) (float64, error) {
	productCode, err := productCodeFromTariff(tariffCode)
	if err != nil {
		return 0, err
	}
	url := fmt.Sprintf("%s/products/%s/electricity-tariffs/%s/standing-charges/?payment_method=DIRECT_DEBIT",
		apiBase, productCode, tariffCode)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	if c.apiKey != "" {
		req.SetBasicAuth(c.apiKey, "")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return 0, fmt.Errorf("standing-charges HTTP %d: %s", resp.StatusCode, body)
	}
	var result struct {
		Results []struct {
			ValueIncVAT float64    `json:"value_inc_vat"`
			ValidFrom   time.Time  `json:"valid_from"`
			ValidTo     *time.Time `json:"valid_to"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return 0, err
	}
	if len(result.Results) == 0 {
		return 0, fmt.Errorf("no standing charges returned for %s", tariffCode)
	}
	// Take the most recently started entry.
	best := result.Results[0]
	for _, r := range result.Results[1:] {
		if r.ValidFrom.After(best.ValidFrom) {
			best = r
		}
	}
	return best.ValueIncVAT, nil
}

// productCodeFromTariff extracts the product code from a tariff code.
// e.g. "E-1R-AGILE-24-10-01-E" → "AGILE-24-10-01"
func productCodeFromTariff(tariffCode string) (string, error) {
	parts := strings.Split(tariffCode, "-")
	if len(parts) < 4 {
		return "", fmt.Errorf("unexpected tariff code format: %s", tariffCode)
	}
	return strings.Join(parts[2:len(parts)-1], "-"), nil
}

// ---------------------------------------------------------------------------
// SMETS2 consumption
// ---------------------------------------------------------------------------

// FetchConsumption returns half-hourly consumption readings for a meter between from and to.
func (c *Client) FetchConsumption(ctx context.Context, mpan, serial string, from, to time.Time) ([]HalfHourlyConsumption, error) {
	page, err := c.oc.Consumption.GetPagesWithContext(ctx, &oe.ConsumptionGetOptions{
		MPN:          mpan,
		SerialNumber: serial,
		FuelType:     oe.FuelTypeElectricity,
		PeriodFrom:   oe.Time(from),
		PeriodTo:     oe.Time(to),
		OrderBy:      oe.String("period"),
	})
	if err != nil {
		return nil, err
	}

	readings := make([]HalfHourlyConsumption, 0, len(page.Results))
	for _, r := range page.Results {
		start, _ := time.Parse(time.RFC3339, r.IntervalStart)
		end, _ := time.Parse(time.RFC3339, r.IntervalEnd)
		readings = append(readings, HalfHourlyConsumption{
			IntervalStart: start,
			IntervalEnd:   end,
			Consumption:   r.Consumption,
		})
	}
	return readings, nil
}
