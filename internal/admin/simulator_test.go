package admin

import (
	"math"
	"testing"
	"time"
)

func num(v float64) *float64 { return &v }

func TestSimulationFullRedemptionRetryAndGatewayFloor(t *testing.T) {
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
	in := SimulationInput{
		PriceCents: 300, Credits: 10, Model: CPUAndRAM, Average: u.PerDelivery, High: Usage{CPUSeconds: num(16)}, CPURate: num(36), RAMRate: num(0), TransferRate: num(0),
		MonthlyOtherFixed: num(30), StorageRate: num(0), MonthlyPurchases: num(100), FreeCohortCost: num(3), FreeCohortBuyers: num(6), FreeCohortLabel: "jan: todos os 18 inscritos, inclusive não compradores",
		HumanHourlyRate: num(0), GatewayPercent: num(10), GatewayFixed: num(.1), GatewayMinimum: num(.5), RefundPercent: num(0), TaxPercent: num(0), TargetMarginPercent: num(25),
	}
	s, err := Simulate(in)
	if err != nil {
		t.Fatal(err)
	}
	a, b := s.Scenarios[0], s.Scenarios[1]
	for _, item := range []struct {
		name      string
		got, want float64
	}{{"direct", a.DirectPerDeliveryBRL, .08}, {"redeem all", a.ConversionBRL, .8}, {"minimum", a.GatewayBRL, .5}, {"cohort", a.FreeBRL, .5}, {"contribution", a.ContributionBRL, 1.2}, {"after fixed", a.AfterAllocationBRL, .9}, {"high", b.ConversionBRL, 1.6}} {
		if math.Abs(item.got-item.want) > 1e-9 {
			t.Errorf("%s got %g want %g", item.name, item.got, item.want)
		}
	}
	if *a.BreakEvenCents != 210 || *a.TargetPriceCents != 280 {
		t.Fatalf("unexpected target prices: %d and %d", *a.BreakEvenCents, *a.TargetPriceCents)
	}
	in.PriceCents = 600
	s, err = Simulate(in)
	if err != nil || math.Abs(s.Scenarios[0].GatewayBRL-.7) > 1e-9 {
		t.Fatalf("wrong fee above minimum: %v, %v", s, err)
	}
}

func TestMissingValuesAndPreventDoubleCounting(t *testing.T) {
	in := SimulationInput{PriceCents: 300, Credits: 10, Model: FixedHosting, MonthlyHosting: num(120), MonthlyPurchases: num(60), FreeCohortCost: num(3), FreeCohortLabel: "coorte teste", FreeCohortBuyers: num(0)}
	s, err := Simulate(in)
	if err != nil {
		t.Fatal(err)
	}
	a := s.Scenarios[0]
	if a.FixedAllocationBRL != 2 || a.BreakEvenCents != nil || a.TargetPriceCents != nil || len(a.MissingFixed) != 2 || len(a.MissingVariable) == 0 {
		t.Fatalf("invalid partial result: %#v", a)
	}
	in.CPURate = num(1)
	if _, err := Simulate(in); err == nil {
		t.Fatal("double-counted compute and hosting")
	}
	in.Model = WorkerTime
	in.MonthlyHosting = nil
	if _, err := Simulate(in); err == nil {
		t.Fatal("double-counted worker and CPU")
	}
	in.CPURate = nil
	in.WorkerRate = num(360)
	in.Average.WorkerSeconds = num(1)
	if res, err := Simulate(in); err != nil || res.Scenarios[0].DirectPerDeliveryBRL != .1 {
		t.Fatalf("worker model: %v, %v", res, err)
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
