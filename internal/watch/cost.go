package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// What keeps the bill small and known before anything is made:
//
//   - The cost follows the schedule alone. Visitors of the app do not change
//     it, and neither does the app being down: a failed run is not retried.
//   - No browser: the lightest runtime, the least memory a canary may have,
//     and a hard stop after TimeoutSeconds.
//   - Logs and artifacts are deleted after KeepDays.
//   - The estimate, and the region it is for, are printed before anything is
//     made, for a person or an agent to judge.
//
// The region is never chosen by price: where data may be kept is a question
// of compliance, and the operator's to answer. CompareRegion is only a
// second price to print next to the first.
const (
	DefaultEvery   = 5 * time.Minute
	CompareRegion  = "us-west-2" // among the cheapest per run
	TimeoutSeconds = 15
	MemoryMB       = 960 // the least Synthetics takes
	KeepDays       = 7

	monthMinutes = 31 * 24 * 60
)

// Prices are what AWS charges in one region, in USD.
type Prices struct {
	Run    float64 // one canary run
	Alarm  float64 // an alarm, a month
	Metric float64 // a custom metric, a month
	LogGB  float64 // a GB of logs taken in
	// Listed is false when the price list could not be read and these are
	// the highest prices known instead.
	Listed bool
}

// dearest are the highest prices among ten regions on 2026-12-24.
var dearest = Prices{Run: 0.0022, Alarm: 0.135, Metric: 0.30, LogGB: 0.90}

const (
	// The highest of the same ten regions; Lambda has a price list of its own.
	lambdaGBSecond = 0.00002292
	// S3 and SNS mail are cents at this volume; this covers both.
	storageMonth = 0.25
	// The custom metrics Synthetics publishes for a canary: 7 while it passes
	// (seen on 2026-12-24), and more once a run fails.
	metrics = 10
	// What a run logs, from AWS's own pricing example.
	logGBPerRun = 0.00015
)

// PriceList is where AWS publishes its prices, open to anyone.
const PriceList = "https://pricing.us-east-1.amazonaws.com"

// ReadPrices takes the CloudWatch prices of region from the price list at
// base. When they cannot be read it returns the highest known prices.
func ReadPrices(ctx context.Context, base, region string) Prices {
	p, err := readPrices(ctx, base, region)
	if err != nil {
		return dearest
	}
	return p
}

func readPrices(ctx context.Context, base, region string) (Prices, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/offers/v1.0/aws/AmazonCloudWatch/current/"+region+"/index.json", nil)
	if err != nil {
		return Prices{}, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return Prices{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Prices{}, fmt.Errorf("price list: HTTP %d", res.StatusCode)
	}
	var list struct {
		Products map[string]struct {
			Attributes struct {
				UsageType string `json:"usagetype"`
			} `json:"attributes"`
		} `json:"products"`
		Terms struct {
			OnDemand map[string]map[string]struct {
				PriceDimensions map[string]struct {
					BeginRange   string            `json:"beginRange"`
					PricePerUnit map[string]string `json:"pricePerUnit"`
				} `json:"priceDimensions"`
			}
		} `json:"terms"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&list); err != nil {
		return Prices{}, err
	}
	p := Prices{Listed: true}
	for sku, prod := range list.Products {
		u := prod.Attributes.UsageType
		if strings.HasPrefix(u, "Global-") {
			continue // the free tier, which other things in the account may use up
		}
		var into *float64
		for suffix, f := range map[string]*float64{"CW:Canary-runs": &p.Run, "CW:AlarmMonitorUsage": &p.Alarm, "CW:MetricMonitorUsage": &p.Metric, "DataProcessing-Bytes": &p.LogGB} {
			if u == suffix || strings.HasSuffix(u, "-"+suffix) {
				into = f
			}
		}
		if into == nil {
			continue
		}
		for _, term := range list.Terms.OnDemand[sku] {
			for _, d := range term.PriceDimensions {
				var usd float64
				if _, err := fmt.Sscanf(d.PricePerUnit["USD"], "%g", &usd); err == nil && (d.BeginRange == "0" || d.BeginRange == "") {
					*into = max(*into, usd)
				}
			}
		}
	}
	if p.Run == 0 || p.Alarm == 0 || p.Metric == 0 || p.LogGB == 0 {
		return Prices{}, errors.New("price list: a price is missing")
	}
	return p, nil
}

// Estimate is the most a month of 31 days should cost, in USD: every run
// takes its full time, and no free tier is counted.
type Estimate struct {
	Runs                         int
	Canary, Lambda, Logs, Alerts float64
}

// Total is the sum.
func (e Estimate) Total() float64 { return e.Canary + e.Lambda + e.Logs + e.Alerts }

// EstimateMonth is the cost of a run every so many minutes.
func EstimateMonth(p Prices, every time.Duration) Estimate {
	if every <= 0 {
		return Estimate{}
	}
	runs := int(monthMinutes / every.Minutes())
	n := float64(runs)
	return Estimate{
		Runs:   runs,
		Canary: n * p.Run,
		Lambda: n * TimeoutSeconds * MemoryMB / 1024 * lambdaGBSecond,
		Logs:   n*logGBPerRun*p.LogGB + storageMonth,
		Alerts: metrics*p.Metric + p.Alarm,
	}
}

// Rate checks how often to run and writes it the way Synthetics takes it.
func Rate(every time.Duration) (string, error) {
	m := int(every / time.Minute)
	switch {
	case every%time.Minute != 0 || m < 1 || m > 60:
		return "", errors.New("--every takes whole minutes from 1m to 60m (1h) in the cloud")
	case m == 1:
		return "rate(1 minute)", nil
	case m == 60:
		return "rate(1 hour)", nil
	}
	return fmt.Sprintf("rate(%d minutes)", m), nil
}
