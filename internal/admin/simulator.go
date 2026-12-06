package admin

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// Usage contains available resource telemetry. Nil means unavailable, not zero.
// The electricity simulation does not infer power or time from this telemetry.
type Usage struct {
	CPUSeconds, RAMGBHours, WorkerSeconds, ChargedGB *float64
}

func bounded(v, max float64) bool { return v >= 0 && v <= max }

type SimulationInput struct {
	TariffBRLPerKWh, PowerWatts, SecondsPerSticker float64
	Quantity                                       int64
	OtherPackageBRL, FixedFeeBRL                   float64
	PercentageFee, MarginPercent                   float64
}

type Simulation struct {
	UnitKWh, PackageKWh                       float64
	UnitElectricityBRL, PackageElectricityBRL float64
	SuggestedPriceCents                       *int64
}

// Simulate estimates electricity at constant average power during processing.
// Fees and margin are percentages of the gross price, not markup on costs.
func Simulate(in SimulationInput) (Simulation, error) {
	if !bounded(in.TariffBRLPerKWh, 1e9) || !(in.PowerWatts > 0 && in.PowerWatts <= 1e9) || !(in.SecondsPerSticker > 0 && in.SecondsPerSticker <= 1e9) {
		return Simulation{}, errors.New("Informe uma tarifa não negativa e valores positivos para potência e tempo (até 1 bilhão por campo).")
	}
	if in.Quantity < 1 || in.Quantity > 1_000_000 {
		return Simulation{}, errors.New("Informe uma quantidade inteira entre 1 e 1.000.000 de figurinhas.")
	}
	if !bounded(in.OtherPackageBRL, 1e9) || !bounded(in.FixedFeeBRL, 1e9) {
		return Simulation{}, errors.New("Custos adicionais e taxa fixa devem estar entre R$ 0 e R$ 1 bilhão.")
	}
	if !bounded(in.PercentageFee, 100) || !bounded(in.MarginPercent, 100) || in.PercentageFee+in.MarginPercent >= 100 {
		return Simulation{}, errors.New("A taxa percentual e a margem devem ser não negativas e somar menos de 100%.")
	}

	unitKWh := in.PowerWatts * in.SecondsPerSticker / 3_600_000
	packageKWh := unitKWh * float64(in.Quantity)
	s := Simulation{
		UnitKWh: unitKWh, PackageKWh: packageKWh,
		UnitElectricityBRL: unitKWh * in.TariffBRLPerKWh, PackageElectricityBRL: packageKWh * in.TariffBRLPerKWh,
	}
	cost := s.PackageElectricityBRL + in.OtherPackageBRL + in.FixedFeeBRL
	priceCents := cost * 10_000 / (100 - (in.PercentageFee + in.MarginPercent))
	// Match the price range of the existing simulator. Round estimates up to
	// whole cents, allowing a few ulps at integer boundaries for float error.
	const maxPriceCents = 100_000_000
	nearest := math.Round(priceCents)
	if nearest > 0 && math.Abs(priceCents-nearest) <= 8*(math.Nextafter(nearest, math.Inf(1))-nearest) {
		priceCents = nearest
	}
	if priceCents <= maxPriceCents {
		cents := int64(math.Ceil(priceCents))
		s.SuggestedPriceCents = &cents
	}
	return s, nil
}

type simField struct{ Name, Label, Value, InputMode string }

func (h *Handler) simulator(w http.ResponseWriter, r *http.Request, csrf string) {
	data := pageData{Title: "Simulador de preços", Mode: "simulator", CSRF: csrf}
	var in SimulationInput
	var invalid string
	for _, f := range []struct {
		name, label string
		optional    bool
		dst         *float64
	}{
		{"tariff", "Tarifa de energia (R$/kWh)", false, &in.TariffBRLPerKWh},
		{"power", "Potência média durante o processamento (W)", false, &in.PowerWatts},
		{"seconds", "Tempo de processamento por figurinha (s)", false, &in.SecondsPerSticker},
		{"quantity", "Figurinhas no pacote", false, nil},
		{"other_costs", "Outros custos por pacote (R$)", true, &in.OtherPackageBRL},
		{"fixed_fee", "Taxa fixa por venda (R$)", true, &in.FixedFeeBRL},
		{"fee_percent", "Taxa percentual sobre o preço (%)", true, &in.PercentageFee},
		{"margin", "Margem desejada sobre o preço (%)", true, &in.MarginPercent},
	} {
		value := strings.TrimSpace(r.PostForm.Get(f.name))
		field := simField{f.name, f.label, value, "decimal"}
		if f.dst == nil {
			field.InputMode = "numeric"
		}
		if f.optional {
			data.SimOptional = append(data.SimOptional, field)
			data.SimOptionsFilled = data.SimOptionsFilled || value != ""
		} else {
			data.SimRequired = append(data.SimRequired, field)
		}
		if r.Method != http.MethodPost || (f.optional && value == "") || invalid != "" {
			continue
		}

		var err error
		if f.dst == nil {
			in.Quantity, err = strconv.ParseInt(value, 10, 64)
		} else {
			*f.dst, err = strconv.ParseFloat(strings.ReplaceAll(value, ",", "."), 64)
		}
		if err != nil || len(value) > 32 || strings.Trim(value, "0123456789,.") != "" {
			invalid = f.label
		}
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		if invalid != "" {
			data.Message = "Confira o valor de: " + invalid + ". Use vírgula ou ponto para decimais, sem separador de milhar."
			h.render(w, http.StatusBadRequest, data)
			return
		}
		if result, err := Simulate(in); err != nil {
			data.Message = err.Error()
			status = http.StatusBadRequest
		} else {
			data.SimResults = []dataRow{
				{"Consumo por figurinha", simDecimal(result.UnitKWh, 9) + " kWh"},
				{"Consumo do pacote", simDecimal(result.PackageKWh, 9) + " kWh"},
				{"Custo de energia por figurinha", "R$ " + simDecimal(result.UnitElectricityBRL, 6)},
				{"Custo de energia do pacote", "R$ " + simDecimal(result.PackageElectricityBRL, 6)},
			}
			if result.SuggestedPriceCents != nil {
				data.SimPrice = strings.ReplaceAll(brl(*result.SuggestedPriceCents), ".", ",")
			}
		}
	}
	h.render(w, status, data)
}

func simDecimal(v float64, places int) string {
	min := math.Pow10(-places)
	if v > 0 && v < min {
		return "< " + strings.ReplaceAll(strconv.FormatFloat(min, 'f', places, 64), ".", ",")
	}
	n := strconv.FormatFloat(v, 'f', places, 64)
	return strings.ReplaceAll(strings.TrimRight(strings.TrimRight(n, "0"), "."), ".", ",")
}
