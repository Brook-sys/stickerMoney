package admin

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// CostModel selects exactly one way of pricing compute resources.
type CostModel string

const (
	CPUAndRAM    CostModel = "cpu_ram"
	WorkerTime   CostModel = "worker"
	FixedHosting CostModel = "fixed"
)

// Usage contains measured or explicitly estimated per-delivery quantities.
// For the average scenario, divide total resource use across all attempts in
// the window (including failures) by deliveries, not by attempts. High is a
// separately specified stress scenario, not an inferred percentile of cost.
// Nil values represent missing measurements; zero is an explicit value.
type Usage struct {
	CPUSeconds, RAMGBHours, WorkerSeconds, ChargedGB *float64
}

// SimulationInput uses BRL, decimal GB and wall-clock hours where indicated.
// PriceCents is the gross package price. Percent values are in [0,100], not
// fractions. Sandbox estimates do not calculate tax obligations or round fees
// by provider rules. FreeCohortCost must include free generation for members
// of the stated cohort who never bought; do not also include it in Usage.
type SimulationInput struct {
	PriceCents, Credits                                                               int64
	Model                                                                             CostModel
	Average, High                                                                     Usage
	CPURate, RAMRate, WorkerRate, TransferRate                                        *float64
	MonthlyHosting, MonthlyOtherFixed, StorageRate, MonthlyStoredGB, MonthlyPurchases *float64
	FreeCohortCost, FreeCohortBuyers                                                  *float64
	FreeCohortLabel                                                                   string
	HumanHourlyRate, HumanMinutesPerPurchase                                          *float64
	GatewayPercent, GatewayFixed, GatewayMinimum                                      *float64
	RefundPercent, TaxPercent, TargetMarginPercent                                    *float64
}

type Simulation struct {
	Scenarios []Scenario
}

type Scenario struct {
	Name                                                                                                        string
	GrossBRL                                                                                                    float64
	GatewayBRL, DirectPerDeliveryBRL, ConversionBRL, FreeBRL, SupportBRL, RefundBRL, TaxBRL, FixedAllocationBRL float64
	ContributionBRL, AfterAllocationBRL                                                                         float64
	BreakEvenCents, TargetPriceCents                                                                            *int64
	MissingVariable, MissingFixed                                                                               []string
}

// Simulate forecasts full redemption in each scenario. Missing items are
// explicitly reported; partial totals are not profit. Price recommendations
// are withheld when required costs or volumes are not known.
func Simulate(in SimulationInput) (Simulation, error) {
	if in.PriceCents < 1 || in.PriceCents > 100_000_000 || in.Credits < 1 || in.Credits > 1_000_000 {
		return Simulation{}, errors.New("preço em centavos ou quantidade de créditos inválidos")
	}
	if in.Model != CPUAndRAM && in.Model != WorkerTime && in.Model != FixedHosting {
		return Simulation{}, errors.New("selecione um modelo de processamento")
	}
	for _, p := range []*float64{in.GatewayPercent, in.RefundPercent, in.TaxPercent, in.TargetMarginPercent} {
		if p != nil && !bounded(*p, 100) {
			return Simulation{}, errors.New("percentuais devem estar entre 0 e 100")
		}
	}
	for _, p := range []*float64{in.CPURate, in.RAMRate, in.WorkerRate, in.TransferRate, in.MonthlyHosting, in.MonthlyOtherFixed, in.StorageRate, in.MonthlyStoredGB, in.MonthlyPurchases, in.FreeCohortCost, in.FreeCohortBuyers, in.HumanHourlyRate, in.HumanMinutesPerPurchase, in.GatewayFixed, in.GatewayMinimum, in.Average.CPUSeconds, in.Average.RAMGBHours, in.Average.WorkerSeconds, in.Average.ChargedGB, in.High.CPUSeconds, in.High.RAMGBHours, in.High.WorkerSeconds, in.High.ChargedGB} {
		if p != nil && !bounded(*p, 1e9) {
			return Simulation{}, errors.New("valores devem ser finitos e estar entre 0 e 1 bilhão")
		}
	}
	if in.FreeCohortBuyers != nil && math.Trunc(*in.FreeCohortBuyers) != *in.FreeCohortBuyers || in.MonthlyPurchases != nil && math.Trunc(*in.MonthlyPurchases) != *in.MonthlyPurchases {
		return Simulation{}, errors.New("volume mensal e tamanho da coorte devem ser inteiros")
	}
	if in.Model != FixedHosting && in.MonthlyHosting != nil && *in.MonthlyHosting != 0 || in.Model != CPUAndRAM && (enabled(in.CPURate) || enabled(in.RAMRate)) || in.Model != WorkerTime && enabled(in.WorkerRate) {
		return Simulation{}, errors.New("use somente as tarifas do modelo escolhido; não conte computação duas vezes")
	}
	return Simulation{Scenarios: []Scenario{scenario(in, "Custo médio", in.Average), scenario(in, "Custo alto", in.High)}}, nil
}

func bounded(v, max float64) bool { return v >= 0 && v <= max }
func enabled(p *float64) bool     { return p != nil && *p != 0 }

type pieces struct{ missing []string }

func (p *pieces) value(v *float64, name string) float64 {
	if v == nil {
		p.missing = append(p.missing, name)
		return 0
	}
	return *v
}

func (p *pieces) multiply(rate, qty *float64, name string) float64 {
	r := p.value(rate, name+" (tarifa)")
	if r == 0 {
		return 0
	}
	return r * p.value(qty, name+" (quantidade)")
}

func scenario(in SimulationInput, name string, use Usage) Scenario {
	var variable, fixed pieces
	s := Scenario{Name: name, GrossBRL: float64(in.PriceCents) / 100}
	s.DirectPerDeliveryBRL = variable.multiply(in.TransferRate, use.ChargedGB, "Transferência")
	switch in.Model {
	case CPUAndRAM:
		s.DirectPerDeliveryBRL += variable.multiply(in.CPURate, use.CPUSeconds, "CPU")/3600 + variable.multiply(in.RAMRate, use.RAMGBHours, "RAM")
	case WorkerTime:
		s.DirectPerDeliveryBRL += variable.multiply(in.WorkerRate, use.WorkerSeconds, "Worker ativo") / 3600
	}
	s.ConversionBRL = s.DirectPerDeliveryBRL * float64(in.Credits)
	fixedMonthly := fixed.value(in.MonthlyOtherFixed, "Outros fixos mensais") + fixed.multiply(in.StorageRate, in.MonthlyStoredGB, "Armazenamento")
	if in.Model == FixedHosting {
		fixedMonthly += fixed.value(in.MonthlyHosting, "Hospedagem mensal")
	}
	if fixedMonthly > 0 {
		if !enabled(in.MonthlyPurchases) {
			fixed.missing = append(fixed.missing, "Compras mensais (volume positivo)")
		} else {
			s.FixedAllocationBRL = fixedMonthly / *in.MonthlyPurchases
		}
	}
	free := variable.value(in.FreeCohortCost, "Custo de gratuidades na coorte")
	if free > 0 {
		if strings.TrimSpace(in.FreeCohortLabel) == "" {
			variable.missing = append(variable.missing, "Definição/janela da coorte de gratuidades")
		}
		if !enabled(in.FreeCohortBuyers) {
			variable.missing = append(variable.missing, "Compradores da coorte (volume positivo)")
		} else {
			s.FreeBRL = free / *in.FreeCohortBuyers
		}
	}
	s.SupportBRL = variable.multiply(in.HumanHourlyRate, in.HumanMinutesPerPurchase, "Trabalho humano") / 60
	gPct := variable.value(in.GatewayPercent, "Gateway percentual") / 100
	gFixed := variable.value(in.GatewayFixed, "Gateway fixo")
	gMin := variable.value(in.GatewayMinimum, "Piso do gateway")
	refund := variable.value(in.RefundPercent, "Reembolsos") / 100
	tax := variable.value(in.TaxPercent, "Tributos") / 100
	s.GatewayBRL = math.Max(gMin, s.GrossBRL*gPct+gFixed)
	s.RefundBRL, s.TaxBRL = s.GrossBRL*refund, s.GrossBRL*tax
	variableCost := s.ConversionBRL + s.FreeBRL + s.SupportBRL
	s.ContributionBRL = s.GrossBRL - s.GatewayBRL - variableCost - s.RefundBRL - s.TaxBRL
	s.AfterAllocationBRL = s.ContributionBRL - s.FixedAllocationBRL
	s.MissingVariable, s.MissingFixed = variable.missing, fixed.missing
	if len(s.MissingVariable)+len(s.MissingFixed) == 0 {
		total := variableCost + s.FixedAllocationBRL
		s.BreakEvenCents = lowestPrice(total, refund+tax, gPct, gFixed, gMin)
		if in.TargetMarginPercent != nil {
			s.TargetPriceCents = lowestPrice(total, refund+tax+*in.TargetMarginPercent/100, gPct, gFixed, gMin)
		}
	}
	return s
}

// The floor and percentage+fixed fee are alternatives; both inequalities
// must hold to satisfy the margin against the larger fee. Search whole cents
// instead of rounding an estimated fractional-cent result downward.
func lowestPrice(cost, deductions, gatewayRate, gatewayFixed, gatewayMin float64) *int64 {
	if deductions+gatewayRate >= 1 || deductions >= 1 {
		return nil
	}
	ok := func(c int64) bool {
		p := float64(c) / 100
		available := p*(1-deductions) - math.Max(gatewayMin, p*gatewayRate+gatewayFixed)
		// A boundary at a whole cent can differ by a few floating-point ulps
		// after the preceding percent/cost calculations. Avoid a spurious cent
		// in that case without rounding costs or changing fee semantics.
		scale := math.Max(p, cost)
		return available >= cost-8*(math.Nextafter(scale, math.Inf(1))-scale)
	}
	var low, high int64 = 1, 100_000_000
	if !ok(high) {
		return nil
	}
	for low < high {
		mid := low + (high-low)/2
		if ok(mid) {
			high = mid
		} else {
			low = mid + 1
		}
	}
	return &low
}

type simField struct{ Name, Label, Value string }

func (h *Handler) simulator(w http.ResponseWriter, r *http.Request, csrf string) {
	data := pageData{Title: "Simulador de preços", Mode: "simulator", CSRF: csrf}
	in := SimulationInput{Model: CPUAndRAM}
	status := http.StatusOK
	value := func(name string) string { return strings.TrimSpace(r.PostForm.Get(name)) }
	if r.Method == http.MethodPost {
		in.Model = CostModel(value("model"))
		in.FreeCohortLabel = value("cohort")
	}
	data.SimModel, data.CohortLabel = in.Model, in.FreeCohortLabel
	invalid := false
	data.SimFields = []simField{{"price", "Preço do pacote (centavos BRL)", value("price")}, {"credits", "Créditos (uso integral)", value("credits")}}
	for _, f := range []struct {
		name, label string
		dst         **float64
	}{
		{"avg_cpu", "Médio: CPU por entrega (segundos)", &in.Average.CPUSeconds}, {"high_cpu", "Alto: CPU por entrega (segundos)", &in.High.CPUSeconds},
		{"avg_ram", "Médio: RAM por entrega (GB-h)", &in.Average.RAMGBHours}, {"high_ram", "Alto: RAM por entrega (GB-h)", &in.High.RAMGBHours},
		{"avg_worker", "Médio: worker ativo por entrega (segundos)", &in.Average.WorkerSeconds}, {"high_worker", "Alto: worker ativo por entrega (segundos)", &in.High.WorkerSeconds},
		{"avg_gb", "Médio: transferência cobrada por entrega (GB)", &in.Average.ChargedGB}, {"high_gb", "Alto: transferência cobrada por entrega (GB)", &in.High.ChargedGB},
		{"cpu", "CPU (R$/vCPU-h)", &in.CPURate}, {"ram", "RAM (R$/GB-h)", &in.RAMRate}, {"worker", "Worker ativo (R$/h)", &in.WorkerRate}, {"transfer", "Transferência cobrada (R$/GB)", &in.TransferRate},
		{"hosting", "Hospedagem fixa incluindo CPU/RAM (R$/mês)", &in.MonthlyHosting}, {"other_fixed", "Outros custos fixos (R$/mês)", &in.MonthlyOtherFixed}, {"storage", "Armazenamento (R$/GB-mês)", &in.StorageRate}, {"stored", "Armazenamento médio (GB)", &in.MonthlyStoredGB}, {"monthly", "Compras pressupostas por mês", &in.MonthlyPurchases},
		{"free", "Custo total de gratuidades da coorte (R$)", &in.FreeCohortCost}, {"buyers", "Compradores na coorte", &in.FreeCohortBuyers},
		{"human", "Trabalho humano (R$/h)", &in.HumanHourlyRate}, {"minutes", "Trabalho humano (minutos/compra)", &in.HumanMinutesPerPurchase},
		{"gateway_pct", "Gateway (%)", &in.GatewayPercent}, {"gateway_fixed", "Gateway fixo (R$/compra)", &in.GatewayFixed}, {"gateway_min", "Piso da tarifa (R$/compra)", &in.GatewayMinimum}, {"refund", "Reembolsos (% do bruto)", &in.RefundPercent}, {"tax", "Tributos (% do bruto)", &in.TaxPercent}, {"target", "Margem-alvo após rateio (% do bruto)", &in.TargetMarginPercent},
	} {
		v := value(f.name)
		data.SimFields = append(data.SimFields, simField{f.name, f.label, v})
		if v == "" {
			continue
		}
		n, err := strconv.ParseFloat(strings.ReplaceAll(v, ",", "."), 64)
		if err != nil || !bounded(n, 1e9) {
			invalid = true
			continue
		}
		*f.dst = &n
	}
	if r.Method == http.MethodPost {
		var e1, e2 error
		in.PriceCents, e1 = strconv.ParseInt(value("price"), 10, 64)
		in.Credits, e2 = strconv.ParseInt(value("credits"), 10, 64)
		if invalid || e1 != nil || e2 != nil || len(in.FreeCohortLabel) > 200 {
			data.Message = "Confira os campos numéricos e a descrição da coorte."
			status = http.StatusBadRequest
		} else if result, err := Simulate(in); err != nil {
			data.Message = err.Error()
			status = http.StatusBadRequest
		} else {
			data.Simulation = &result
		}
	}
	h.render(w, status, data)
}
