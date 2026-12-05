package admin

import (
	"errors"
	"strconv"
)

func appendResourceAverages(data *pageData, page AttemptPage) {
	label := "Recursos por entrega (inclui falhas e retries)"
	if page.Truncated || page.Deliveries == nil || *page.Deliveries <= 0 {
		data.Telemetry = append(data.Telemetry, dataRow{label, "Sem dados da seleção completa e de suas entregas distintas"})
		return
	}
	s, err := SummarizeResources(page, *page.Deliveries)
	if err != nil {
		data.Telemetry = append(data.Telemetry, dataRow{label, noData})
		return
	}
	data.Telemetry = append(data.Telemetry, dataRow{"Entregas distintas na seleção", strconv.Itoa(s.Deliveries)})
	for _, v := range []struct {
		name  string
		value *float64
	}{
		{"CPU por entrega (s)", s.PerDelivery.CPUSeconds}, {"RAM por entrega (GB-h)", s.PerDelivery.RAMGBHours},
		{"Worker ativo por entrega (s)", s.PerDelivery.WorkerSeconds}, {"Transferência cobrada por entrega (GB)", s.PerDelivery.ChargedGB},
	} {
		amount := noData
		if v.value != nil {
			amount = strconv.FormatFloat(*v.value, 'g', 6, 64)
		}
		data.Telemetry = append(data.Telemetry, dataRow{v.name, amount})
	}
}

// ResourceSummary aggregates measurements without treating missing values as
// zero. Costing callers can use PerDelivery as the average simulation input;
// Total includes failed attempts and retries. It does not include peak RAM as
// an approximation for GB-h.
type ResourceSummary struct {
	Attempts, Deliveries           int
	Total, PerAttempt, PerDelivery Usage
}

// SummarizeResources expects one complete attempt set for the stated population
// and a deduplicated delivery count covering exactly the same selection. A
// truncated page cannot safely provide totals. A missing stage measurement must
// remain nil unless it is known that the stage did not run (record zero).
func SummarizeResources(page AttemptPage, deliveries int) (ResourceSummary, error) {
	if page.Truncated || deliveries < 0 || deliveries > len(page.Attempts) || len(page.Attempts) > telemetryLimit {
		return ResourceSummary{}, errors.New("amostra incompleta ou contagem de entregas incompatível")
	}
	s := ResourceSummary{Attempts: len(page.Attempts), Deliveries: deliveries}
	if s.Attempts == 0 {
		return s, nil
	}
	var totals [4]float64
	complete := [4]bool{true, true, true, true}
	for _, a := range page.Attempts {
		var worker, transfer *float64
		if a.WorkerActive != nil && *a.WorkerActive >= 0 {
			seconds := a.WorkerActive.Seconds()
			worker = &seconds
		}
		if a.ChargedBytes != nil && *a.ChargedBytes >= 0 {
			gb := float64(*a.ChargedBytes) / 1e9
			transfer = &gb
		}
		for i, v := range []*float64{a.CPUSeconds, a.RAMGBHours, worker, transfer} {
			if v == nil || !bounded(*v, 1e18) {
				complete[i] = false
				continue
			}
			totals[i] += *v
		}
	}
	for i, dst := range []struct{ total, perAttempt, perDelivery **float64 }{
		{&s.Total.CPUSeconds, &s.PerAttempt.CPUSeconds, &s.PerDelivery.CPUSeconds},
		{&s.Total.RAMGBHours, &s.PerAttempt.RAMGBHours, &s.PerDelivery.RAMGBHours},
		{&s.Total.WorkerSeconds, &s.PerAttempt.WorkerSeconds, &s.PerDelivery.WorkerSeconds},
		{&s.Total.ChargedGB, &s.PerAttempt.ChargedGB, &s.PerDelivery.ChargedGB},
	} {
		if !complete[i] {
			continue
		}
		v := totals[i]
		mean := v / float64(s.Attempts)
		*dst.total, *dst.perAttempt = &v, &mean
		if deliveries > 0 {
			avg := v / float64(deliveries)
			*dst.perDelivery = &avg
		}
	}
	return s, nil
}
