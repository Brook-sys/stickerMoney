package admin

import (
	"context"
	"time"
)

type chartBar struct {
	Label, Value string
	Width        int
}

type dailySeries struct {
	Label string
	Max   string
	Bars  []chartBar
}

type activityView struct {
	Message string
	Series  []dailySeries
}

func makeActivityView(ctx context.Context, s Store, w Window, maxDays int) activityView {
	store, ok := s.(ActivityStore)
	if !ok {
		return activityView{Message: "A atividade diária não está disponível nesta instalação."}
	}
	days, err := store.DailyActivity(ctx, w)
	if err != nil || len(days) > maxDays {
		return activityView{Message: "Não foi possível consultar a atividade diária agora."}
	}
	if len(days) == 0 {
		return activityView{Message: "O período ainda não tem um dia com observações."}
	}
	series := []dailySeries{{Label: "Compras confirmadas"}, {Label: "Entregas grátis"}, {Label: "Entregas pagas"}}
	values := func(d ActivityDay) [3]int64 { return [3]int64{d.Purchases, d.FreeDeliveries, d.PaidDeliveries} }
	var high [3]int64
	for _, d := range days {
		for i, value := range values(d) {
			high[i] = max(high[i], value)
		}
	}
	if high == [3]int64{} {
		return activityView{Message: "Nenhuma compra confirmada ou entrega registrada no período."}
	}
	for _, d := range days {
		label := d.Start.In(w.Start.Location()).Format("02/01")
		for i, value := range values(d) {
			series[i].Bars = append(series[i].Bars, chartBar{label, count(&value), barWidth(value, high[i])})
		}
	}
	for i := range series {
		series[i].Max = count(&high[i])
	}
	return activityView{Series: series}
}

func barWidth(value, limit int64) int {
	if value <= 0 || limit <= 0 {
		return 0
	}
	if value >= limit {
		return 100
	}
	return max(1, int(float64(value)/float64(limit)*100+.5))
}

// localMidnight uses the requested calendar date even in zones where the
// clock jumps forward at midnight. In that case the first hour is absent.
func localMidnight(day time.Time) time.Time {
	y, m, d := day.Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, day.Location())
	if _, _, actual := midnight.Date(); actual != d {
		midnight = midnight.Add(time.Hour)
	}
	return midnight
}
