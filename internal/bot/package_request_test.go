package bot

import "testing"

func TestParsePackageRequest(t *testing.T) {
	for _, tc := range []struct {
		text string
		want PackageRequest
	}{
		{"5,99", PackageRequest{PriceCents: 599}},
		{"R$5.99", PackageRequest{PriceCents: 599}},
		{"quero o plano de R$ 5,99!", PackageRequest{PriceCents: 599}},
		{"manda o de 3 reais", PackageRequest{PriceCents: 300}},
		{"quero 10 créditos", PackageRequest{Credits: 10}},
		{"Eu quero comprar 1 crédito", PackageRequest{Credits: 1}},
		{"10 creditos por R$ 3,00, por favor", PackageRequest{Credits: 10, PriceCents: 300}},
	} {
		if got, ok := parsePackageRequest(tc.text); !ok || got != tc.want {
			t.Errorf("%q: got %+v (%v), want %+v", tc.text, got, ok, tc.want)
		}
	}
	for _, text := range []string{"2", "10", "quanto custa 10 créditos?", "quero 10 créditos?", "não quero 10 créditos", "10 ou 30 créditos", "paguei R$ 5,99", "10 créditos por 0,00", "0 créditos", "5,99 ou 9,99", "comprar dez:1"} {
		if got, ok := parsePackageRequest(text); ok {
			t.Errorf("%q unexpectedly selected %+v", text, got)
		}
	}
}
