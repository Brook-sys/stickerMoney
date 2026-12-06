package admin

import (
	"math"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func num(v float64) *float64 { return &v }

func TestSimulationEstimatesElectricityAndPrice(t *testing.T) {
	in := SimulationInput{TariffBRLPerKWh: 1.2, PowerWatts: 180, SecondsPerSticker: 10, Quantity: 10}
	s, err := Simulate(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		label     string
		got, want float64
	}{
		{"unit kWh", s.UnitKWh, .0005}, {"package kWh", s.PackageKWh, .005},
		{"unit BRL", s.UnitElectricityBRL, .0006}, {"package BRL", s.PackageElectricityBRL, .006},
	} {
		if math.Abs(check.got-check.want) > 1e-12 {
			t.Errorf("%s: got %g, want %g", check.label, check.got, check.want)
		}
	}
	checkPrice := func(in SimulationInput, want int64) {
		t.Helper()
		s, err := Simulate(in)
		if err != nil || s.SuggestedPriceCents == nil || *s.SuggestedPriceCents != want {
			t.Fatalf("estimated price: want %d cents, got %+v (%v)", want, s, err)
		}
	}
	checkPrice(in, 1)
	in.OtherPackageBRL, in.FixedFeeBRL, in.PercentageFee, in.MarginPercent = 1.3, .4, 10, 20
	checkPrice(in, 244)
	in.TariffBRLPerKWh = 0
	in.OtherPackageBRL = 1
	checkPrice(in, 200) // Exact cent; avoid a spurious extra cent from float arithmetic.
	in.OtherPackageBRL, in.FixedFeeBRL = 0, 0
	checkPrice(in, 0) // Explicit zero tariff, with neither other costs nor fixed fees.
	in.OtherPackageBRL = 1e9
	if s, err := Simulate(in); err != nil || s.SuggestedPriceCents != nil || s.PackageKWh == 0 {
		t.Fatalf("out-of-range price should not hide the energy estimate: %+v (%v)", s, err)
	}
}

func TestSimulationDisplaysTinyCostsWithoutImplyingZero(t *testing.T) {
	if got := simDecimal(.000000001, 6); got != "< 0,000001" {
		t.Fatalf("tiny positive cost displayed as %q", got)
	}
	if got := simDecimal(0, 6); got != "0" {
		t.Fatalf("zero cost displayed as %q", got)
	}
}

func TestSimulationInvalidInputs(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*SimulationInput)
	}{
		{"negative tariff", func(in *SimulationInput) { in.TariffBRLPerKWh = -1 }},
		{"missing power", func(in *SimulationInput) { in.PowerWatts = 0 }},
		{"missing time", func(in *SimulationInput) { in.SecondsPerSticker = 0 }},
		{"infinite power", func(in *SimulationInput) { in.PowerWatts = math.Inf(1) }},
		{"zero quantity", func(in *SimulationInput) { in.Quantity = 0 }},
		{"excess quantity", func(in *SimulationInput) { in.Quantity = 1_000_001 }},
		{"not a number", func(in *SimulationInput) { in.OtherPackageBRL = math.NaN() }},
		{"negative fee", func(in *SimulationInput) { in.FixedFeeBRL = -1 }},
		{"no share for costs", func(in *SimulationInput) { in.PercentageFee, in.MarginPercent = 10, 90 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := SimulationInput{TariffBRLPerKWh: 1.2, PowerWatts: 180, SecondsPerSticker: 10, Quantity: 10}
			tt.change(&in)
			if _, err := Simulate(in); err == nil {
				t.Fatal("accepted invalid input")
			}
		})
	}
}

func TestSimulatorPage(t *testing.T) {
	offer := Offer{ID: "basic", PriceCents: 300, Credits: 10, Version: 1, Active: true}
	s := &fakeStore{offers: []Offer{offer}}
	h := newTestHandler(t, s)
	cookie, csrf := signIn(t, h)
	w := request(h, "GET", "/simulator", nil, cookie, "")
	expect(t, w, 200)
	for _, name := range []string{"tariff", "power", "seconds", "quantity"} {
		if !regexp.MustCompile(`name="` + name + `"[^>]* value="" required`).MatchString(w.Body.String()) {
			t.Fatalf("missing or prefilled required field %q", name)
		}
	}
	if strings.Contains(w.Body.String(), "Preço sugerido do pacote") {
		t.Fatal("showed a result before submitting assumptions")
	}

	form := url.Values{"csrf": {csrf}, "tariff": {"1,2"}, "power": {"180"}, "seconds": {"10.0"}, "quantity": {"10"}}
	w = request(h, "POST", "/simulator", form, cookie, testOrigin)
	expect(t, w, 200)
	if !strings.Contains(w.Body.String(), "R$ 0,01") || strings.Contains(w.Body.String(), "<details open>") {
		t.Fatal("energy-only price missing or unused options expanded")
	}
	form.Set("other_costs", "1,3")
	form.Set("fixed_fee", "0.4")
	form.Set("fee_percent", "10")
	form.Set("margin", "20")
	w = request(h, "POST", "/simulator", form, cookie, testOrigin)
	expect(t, w, 200)
	for _, text := range []string{"0,0005 kWh", "0,005 kWh", "R$ 0,0006", "R$ 0,006", "R$ 2,44", "não altera ofertas", "<details open>"} {
		if !strings.Contains(w.Body.String(), text) {
			t.Fatalf("missing output %q", text)
		}
	}
	for _, invalid := range []struct{ name, value string }{{"tariff", ""}, {"power", "NaN"}, {"seconds", "-1"}, {"quantity", "1,5"}} {
		old := form.Get(invalid.name)
		form.Set(invalid.name, invalid.value)
		w := request(h, "POST", "/simulator", form, cookie, testOrigin)
		expect(t, w, 400)
		if strings.Contains(w.Body.String(), "Preço sugerido do pacote") {
			t.Fatalf("showed a result for invalid input %s", invalid.name)
		}
		form.Set(invalid.name, old)
	}
	form.Del("csrf")
	expect(t, request(h, "POST", "/simulator", form, cookie, testOrigin), 403)
	if len(s.changes) != 0 || len(s.sales) != 0 || len(s.offers) != 1 || s.offers[0] != offer {
		t.Fatal("simulation changed the catalog or sales state")
	}
}

func TestResourceSummaryCountsRetry(t *testing.T) {
	failed := 2 * time.Second
	success := 6 * time.Second
	peak := int64(1024 * 1024 * 64)
	bytes := int64(0)
	page := AttemptPage{Attempts: []Attempt{
		{CPUSeconds: num(2), WorkerActive: &failed, PeakRAMBytes: &peak, ChargedBytes: &bytes},
		{CPUSeconds: num(6), WorkerActive: &success, PeakRAMBytes: &peak, ChargedBytes: &bytes},
	}}
	u, err := SummarizeResources(page, 1)
	if err != nil || *u.Total.CPUSeconds != 8 || *u.PerAttempt.CPUSeconds != 4 || *u.PerDelivery.CPUSeconds != 8 || *u.PerDelivery.WorkerSeconds != 8 || u.PerDelivery.RAMGBHours != nil {
		t.Fatalf("bad attempt totals: %#v, %v", u, err)
	}
}

func TestEmptyPartialAndNoDeliveryTelemetry(t *testing.T) {
	var noAttempt AttemptPage
	res, err := SummarizeResources(noAttempt, 0)
	if err != nil || res.PerAttempt.CPUSeconds != nil || res.PerDelivery.CPUSeconds != nil {
		t.Fatalf("empty sample not unavailable: %#v %v", res, err)
	}
	if _, err := SummarizeResources(AttemptPage{Truncated: true}, 0); err == nil {
		t.Fatal("accepted truncated totals")
	}
	res, err = SummarizeResources(AttemptPage{Attempts: []Attempt{{CPUSeconds: num(3)}, {CPUSeconds: num(1)}}}, 0)
	if err != nil || *res.PerAttempt.CPUSeconds != 2 || res.PerDelivery.CPUSeconds != nil {
		t.Fatalf("should not divide by zero: %#v %v", res, err)
	}
	res, err = SummarizeResources(AttemptPage{Attempts: []Attempt{{CPUSeconds: num(3)}, {}}}, 1)
	if err != nil || res.PerAttempt.CPUSeconds != nil || res.PerDelivery.CPUSeconds != nil {
		t.Fatalf("missing CPU was counted as zero: %#v %v", res, err)
	}
}
