package admin

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const telemetryLimit = 1000
const noData = "Sem dados"

type dataRow struct{ Label, Value string }
type distribution struct {
	Label, Mean, Maximum, P50, P95 string
	Samples                        int
	Histogram                      string
}

type pageData struct {
	Saved                       bool
	PriceInput                  string
	PrivateHTTP                 bool
	PaymentMode                 string
	BrandingEnabled             bool
	CatalogEnabled              bool
	DiagnosticsEnabled          bool
	Diagnostics                 diagnosticView
	SupportEnabled              bool
	Catalog                     catalogView
	CreditPreview               *creditPreview
	Branding                    BrandingSettings
	BrandingChange              *BrandingChange
	Title, Mode, CSRF, Message  string
	Offers                      []Offer
	Offer                       Offer
	Paused                      bool
	PreviewID                   string
	OfferChange                 *OfferChange
	SalesChange                 *SalesChange
	Period, Interval            string
	Highlights, Business        []dataRow
	Snapshot, Operations        []dataRow
	Activity                    activityView
	TelemetryFiltered           bool
	Telemetry, TelemetryFilters []dataRow
	TelemetrySamples            []distribution
	Trend                       []dataRow
	SimRequired, SimOptional    []simField
	SimOptionsFilled            bool
	SimResults                  []dataRow
	SimPrice                    string
}

func brl(cents int64) string { return fmt.Sprintf("R$ %.2f", float64(cents)/100) }
func count(n *int64) string {
	if n == nil {
		return noData
	}
	return groupDigits(strconv.FormatInt(*n, 10))
}

func groupDigits(digits string) string {
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	var b strings.Builder
	b.WriteString(sign)
	for i := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteByte(digits[i])
	}
	return b.String()
}

func localDecimal(s string) string {
	mantissa, exponent, scientific := strings.Cut(s, "e")
	if scientific {
		return localDecimal(mantissa) + "e" + exponent
	}
	whole, fraction, hasFraction := strings.Cut(s, ".")
	if hasFraction {
		return groupDigits(whole) + "," + fraction
	}
	return groupDigits(whole)
}

func amount(n *int64) string {
	if n == nil {
		return noData
	}
	whole, fraction := *n/100, *n%100
	if *n < 0 {
		return fmt.Sprintf("−R$ %s,%02d", groupDigits(strconv.FormatInt(-whole, 10)), -fraction)
	}
	return fmt.Sprintf("R$ %s,%02d", groupDigits(strconv.FormatInt(whole, 10)), fraction)
}
func ratio(top, bottom *int64, divisor float64, unit string) string {
	if top == nil || bottom == nil || *bottom <= 0 {
		return noData
	}
	v := strconv.FormatFloat(float64(*top)/float64(*bottom)/divisor, 'f', 2, 64)
	return fmt.Sprintf("%s%s (n=%s)", unit, localDecimal(v), count(bottom))
}
func fixedDecimal(n float64, precision int) string {
	return localDecimal(strconv.FormatFloat(n, 'f', precision, 64))
}

func size(n *int64) string {
	if n == nil {
		return noData
	}
	return fixedDecimal(float64(*n)/(1<<20), 2) + " MiB"
}
func duration(d *time.Duration) string {
	if d == nil {
		return noData
	}
	return fixedDecimal(d.Seconds(), 3) + " s"
}
func latency(v Latency) string {
	if v.Samples <= 0 {
		return noData
	}
	return fmt.Sprintf("p50 %s / p95 %s (n=%d)", duration(&v.P50), duration(&v.P95), v.Samples)
}
func stamp(t *time.Time, loc *time.Location) string {
	if t == nil {
		return noData
	}
	return t.In(loc).Format("02/01/2006 15:04:05 MST -07:00")
}
func interval(w Window) string {
	return fmt.Sprintf("%s até %s (fim exclusivo)", stamp(&w.Start, w.Start.Location()), stamp(&w.End, w.Start.Location()))
}

func (h *Handler) metrics(w http.ResponseWriter, r *http.Request, csrf string) {
	q := r.URL.Query()
	period := q.Get("period")
	days := 0
	switch period {
	case "", "today":
		period, days = "today", 1
	case "7":
		days = 7
	case "30":
		days = 30
	default:
		http.Error(w, "Período inválido.", http.StatusBadRequest)
		return
	}
	now := h.now().In(h.config.Location)
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, h.config.Location)
	start := localMidnight(noon.AddDate(0, 0, -(days - 1)))
	window := Window{Start: start, End: now}
	tq := TelemetryQuery{Window: window, Profile: q.Get("profile"), Outcome: q.Get("outcome"), Credit: q.Get("credit"), Limit: telemetryLimit}
	for _, v := range []string{tq.Profile, tq.Outcome, tq.Credit} {
		if len(v) > 100 {
			http.Error(w, "Filtro inválido.", http.StatusBadRequest)
			return
		}
	}
	for name, dest := range map[string]*float64{"min_duration": &tq.MinOutputSeconds, "max_duration": &tq.MaxOutputSeconds} {
		if v := q.Get(name); v != "" {
			if len(v) > 32 {
				http.Error(w, "Duração inválida.", http.StatusBadRequest)
				return
			}
			num, err := strconv.ParseFloat(strings.ReplaceAll(v, ",", "."), 64)
			if err != nil || !bounded(num, 86400) {
				http.Error(w, "Duração inválida.", http.StatusBadRequest)
				return
			}
			*dest = num
		}
	}
	if tq.MaxOutputSeconds > 0 && tq.MinOutputSeconds > tq.MaxOutputSeconds {
		http.Error(w, "Intervalo de duração inválido.", http.StatusBadRequest)
		return
	}
	m, err := h.store.Metrics(r.Context(), window)
	if err != nil {
		unavailable(w)
		return
	}
	paused, err := h.store.SalesPaused(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	sales := "Ativas"
	if paused {
		sales = "Pausadas"
	}
	data := pageData{Title: "Métricas e diagnóstico", Mode: "metrics", CSRF: csrf, Period: period, Interval: h.config.Location.String() + " — " + interval(window)}
	data.Highlights = []dataRow{
		{"Pessoas únicas", count(m.People)}, {"Compras confirmadas", count(m.Purchases)},
		{"Gerações pagas entregues", count(m.PaidDelivered)}, {"Líquido conciliado", amount(m.NetCents)},
	}
	data.Business = []dataRow{
		{"Pessoas novas", count(m.NewPeople)}, {"Pessoas recorrentes", count(m.ReturningPeople)},
		{"Compradores únicos", count(m.Buyers)}, {"Reembolsos", count(m.Refunds)},
		{"Bruto confirmado", amount(m.GrossCents)}, {"Valor reembolsado", amount(m.RefundedCents)},
		{"Gerações grátis entregues", count(m.FreeDelivered)},
		{"Compras por comprador", ratio(m.Purchases, m.Buyers, 1, "")}, {"Ticket médio", ratio(m.GrossCents, m.Purchases, 100, "R$ ")},
		{"Gerações pagas por compra (razão de atividade, não consumo por pacote)", ratio(m.PaidDelivered, m.Purchases, 1, "")},
	}
	if m.Cohort != nil {
		c := m.Cohort
		data.Business = append(data.Business, dataRow{"Coorte de aquisição", c.Definition + " — " + interval(c.Window)},
			dataRow{"Funil da coorte: pessoas → receberam grátis → primeira compra após grátis", count(&c.People) + " → " + count(&c.ReceivedFree) + " → " + count(&c.FirstBuyersAfterFree)},
			dataRow{"Gerações grátis antes da primeira compra por comprador na coorte", ratio(&c.FreeBeforeFirstPurchase, &c.FirstBuyers, 1, "")})
	} else {
		data.Business = append(data.Business, dataRow{"Coorte de aquisição", noData})
	}
	wa, cpu := noData, noData
	if m.WhatsAppConnected != nil {
		wa = "Desconectada"
		if *m.WhatsAppConnected {
			wa = "Conectada"
		}
	}
	if m.ContainerCPUPercent != nil {
		cpu = fixedDecimal(*m.ContainerCPUPercent, 2) + "%"
	}
	data.Snapshot = []dataRow{
		{"Sessão do WhatsApp", wa}, {"Novas vendas", sales}, {"Tarefas na fila", count(m.Queue)},
		{"Pedidos pagos sem concessão", count(m.PaidWithoutGrant)}, {"Reservas pendentes", count(m.PendingReservations)},
		{"Idade da tarefa mais antiga na fila", duration(m.OldestQueued)}, {"Workers ativos / limite", count(m.ActiveWorkers) + " / " + count(m.WorkerLimit)},
		{"Memória do contêiner", size(m.ContainerRAMBytes)}, {"CPU do contêiner", cpu}, {"Disco temporário livre", size(m.TempDiskFreeBytes)},
		{"Última alteração da sessão", stamp(m.WhatsAppChanged, h.config.Location)}, {"Última conciliação", stamp(m.LastReconciliation, h.config.Location)},
	}
	data.Operations = []dataRow{
		{"Falhas", count(m.Failures)}, {"Cortes", count(m.Cuts)}, {"Recusas", count(m.Rejections)}, {"Entregas marcadas como incertas", count(m.Uncertain)},
		{"Espera", latency(m.Wait)}, {"Conversão", latency(m.Convert)}, {"Entrega", latency(m.Deliver)},
	}
	for i, e := range m.Errors {
		if i >= 50 {
			break
		}
		data.Operations = append(data.Operations, dataRow{"Erros: " + e.Category, count(&e.Count)})
	}
	data.TelemetryFilters = []dataRow{{"Profile", tq.Profile}, {"Outcome", tq.Outcome}, {"Credit", tq.Credit}, {"Min", durationFilterValue(tq.MinOutputSeconds)}, {"Max", durationFilterValue(tq.MaxOutputSeconds)}}
	data.TelemetryFiltered = tq.Profile != "" || tq.Outcome != "" || tq.Credit != "" || tq.MinOutputSeconds > 0 || tq.MaxOutputSeconds > 0
	if ts, ok := h.store.(TelemetryStore); ok {
		result, err := ts.AttemptTelemetry(r.Context(), tq)
		if err != nil || len(result.Attempts) > telemetryLimit {
			data.Telemetry = []dataRow{{"Telemetria de tentativas", "Indisponível no momento"}}
		} else {
			summarizeTelemetry(&data, result, h.config.Location)
		}
	} else {
		data.Telemetry = []dataRow{{"Telemetria de tentativas", "Não integrada"}}
	}
	data.Activity = makeActivityView(r.Context(), h.store, window, days)
	h.render(w, http.StatusOK, data)
}

func durationFilterValue(v float64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func summarizeTelemetry(data *pageData, page AttemptPage, loc *time.Location) {
	n := len(page.Attempts)
	data.Telemetry = []dataRow{{"Tentativas na amostra", strconv.Itoa(n)}}
	if page.Truncated {
		data.Telemetry = append(data.Telemetry, dataRow{"Amostra parcial", "Limite de registros atingido. Reduza o período para tentar obter uma amostra completa."})
	}
	if n == 0 {
		message := "Nenhuma tentativa corresponde ao período e aos filtros."
		if page.Truncated {
			message = "Nenhuma correspondência na amostra parcial. Não é possível concluir que não houve tentativas."
		}
		data.Telemetry = append(data.Telemetry, dataRow{"Medições", message})
		return
	}
	type item struct {
		name, unit string
		values     []float64
	}
	items := []item{{name: "Espera", unit: "s"}, {name: "Download", unit: "s"}, {name: "Inspeção", unit: "s"}, {name: "Conversão", unit: "s"}, {name: "Upload", unit: "s"}, {name: "Worker ativo", unit: "s"}, {name: "CPU do conversor", unit: "s"}, {name: "RAM-tempo do conversor", unit: "GB-h"}, {name: "Duração de saída", unit: "s"}, {name: "Pico de RAM do conversor", unit: "bytes"}, {name: "Entrada", unit: "bytes"}, {name: "Saída", unit: "bytes"}, {name: "Transferência cobrada", unit: "bytes"}}
	appendValue := func(i int, val float64) {
		if bounded(val, 1e19) {
			items[i].values = append(items[i].values, val)
		}
	}
	type day struct {
		tries, converted int
		seconds          float64
	}
	days := map[string]day{}
	for _, a := range page.Attempts {
		date := a.At.In(loc).Format("2006-01-02")
		d := days[date]
		d.tries++
		if a.Convert != nil && *a.Convert >= 0 {
			d.converted++
			d.seconds += a.Convert.Seconds()
		}
		days[date] = d
		for i, v := range []*time.Duration{a.Wait, a.Download, a.Inspect, a.Convert, a.Upload, a.WorkerActive} {
			if v != nil {
				appendValue(i, v.Seconds())
			}
		}
		for i, v := range []*float64{a.CPUSeconds, a.RAMGBHours, a.OutputSeconds} {
			if v != nil {
				appendValue(i+6, *v)
			}
		}
		for i, v := range []*int64{a.PeakRAMBytes, a.InputBytes, a.OutputBytes, a.ChargedBytes} {
			if v != nil {
				appendValue(i+9, float64(*v))
			}
		}
	}
	for _, i := range items {
		if len(i.values) == 0 {
			data.TelemetrySamples = append(data.TelemetrySamples, distribution{Label: i.name + " (" + i.unit + ")", Mean: noData, Maximum: noData, P50: noData, P95: noData, Histogram: noData})
			continue
		}
		sort.Float64s(i.values)
		count := len(i.values)
		min, max := i.values[0], i.values[count-1]
		var total float64
		var bins [5]int
		for _, v := range i.values {
			total += v
			bin := 0
			if max > min {
				bin = int((v - min) / (max - min) * 5)
				if bin > 4 {
					bin = 4
				}
			}
			bins[bin]++
		}
		show := func(v float64) string { return localDecimal(strconv.FormatFloat(v, 'g', 6, 64)) }
		hist := show(min) + " a " + show(max) + ": " + fmt.Sprint(bins)
		if max == min {
			hist = show(min) + ": " + strconv.Itoa(count)
		}
		data.TelemetrySamples = append(data.TelemetrySamples, distribution{Label: i.name + " (" + i.unit + ")", Samples: count, Mean: show(total / float64(count)), Maximum: show(max), P50: show(i.values[(50*count-1)/100]), P95: show(i.values[(95*count-1)/100]), Histogram: hist})
	}
	appendResourceAverages(data, page)
	keys := make([]string, 0, len(days))
	for d := range days {
		keys = append(keys, d)
	}
	sort.Strings(keys)
	for _, k := range keys {
		d := days[k]
		v := fmt.Sprintf("%d tentativas; média de conversão: %s", d.tries, noData)
		if d.converted > 0 {
			v = fmt.Sprintf("%d tentativas; média de conversão: %s s (n=%d)", d.tries, fixedDecimal(d.seconds/float64(d.converted), 3), d.converted)
		}
		data.Trend = append(data.Trend, dataRow{k, v})
	}
}
