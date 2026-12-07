package bot

import "strings"

type intent uint8

const (
	unknownIntent intent = iota
	menuIntent
	createIntent
	balanceIntent
	statusIntent
	shopIntent
	supportIntent
	cancelIntent
	thanksIntent
	adWelcomeIntent
)

// Match complete phrases, not substrings. In particular, only the explicit
// purchase syntax may pass a nonempty selection to the shop.
func chatIntent(text string) (intent, string) {
	raw := strings.TrimSpace(text)
	raw = strings.TrimPrefix(raw, "/")
	fields := strings.Fields(raw)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "comprar") {
		if len(fields) == 2 && strings.Contains(fields[1], ":") || len(fields) == 3 && strings.EqualFold(fields[1], "confirmar") {
			return shopIntent, strings.Join(fields[1:], " ")
		}
		if strings.Contains(fields[1], ":") {
			return unknownIntent, ""
		}
	}
	normalized := normalizeChat(raw)
	switch normalized {
	case "ola posso ter mais informacoes sobre isso":
		return adWelcomeIntent, ""
	case "menu", "inicio", "voltar", "oi", "ola", "opa", "e ai", "oi tudo bem", "ola tudo bem", "bom dia", "boa tarde", "boa noite", "ajuda", "help":
		return menuIntent, ""
	case "1", "criar", "figurinha", "criar figurinha", "fazer figurinha", "quero fazer uma figurinha", "quero criar figurinha", "como criar figurinha", "como fazer figurinha", "como funciona", "como eu faco uma figurinha":
		return createIntent, ""
	case "2", "saldo", "meu saldo", "meus creditos", "ver saldo", "ver creditos", "consultar saldo", "qual meu saldo", "qual e meu saldo", "quanto tenho de saldo", "quantos creditos tenho", "quantos creditos eu tenho":
		return balanceIntent, ""
	case "3", "comprar", "comprar credito", "comprar creditos", "quero comprar", "quero comprar creditos", "loja", "pacotes", "ver pacotes", "preco", "precos", "quanto custa":
		return shopIntent, ""
	case "4", "status", "ver status", "meu pedido", "acompanhar", "cade minha figurinha", "minha figurinha ja ficou pronta", "ja ficou pronta", "ver fila":
		return statusIntent, ""
	case "5", "suporte", "atendimento", "falar com suporte", "falar com o suporte", "falar com atendente", "falar com um atendente", "preciso de ajuda":
		return supportIntent, ""
	case "obrigado", "obrigada", "valeu", "brigado", "brigada", "muito obrigado", "muito obrigada":
		return thanksIntent, ""
	}
	if strings.EqualFold(raw, "cancelar") {
		return cancelIntent, ""
	}
	if natural := naturalIntent(normalized); natural != unknownIntent {
		return natural, ""
	}
	return unknownIntent, ""
}

// naturalIntent only answers informational menus. A purchase still requires the
// explicit versioned syntax in chatIntent, so an ambiguous free-text message can
// never select or pay for a package.
func naturalIntent(normalized string) intent {
	if normalized == "" || strings.Contains(normalized, "nao quero") || strings.Contains(normalized, "nao preciso") {
		return unknownIntent
	}
	words := make(map[string]bool)
	for _, word := range strings.Fields(normalized) {
		words[word] = true
	}
	switch {
	case words["suporte"] || words["atendente"] || words["atendimento"]:
		return supportIntent
	case words["comprar"] || words["preco"] || words["precos"] || words["pacotes"] || (words["quanto"] && (words["custa"] || words["custam"])):
		return shopIntent
	case words["saldo"] || words["creditos"] || words["credito"]:
		return balanceIntent
	case (words["status"] || words["pronto"] || words["pronta"] || words["acompanhar"] || words["cade"]) && (words["figurinha"] || words["pedido"] || words["video"] || words["pacote"]):
		return statusIntent
	case (words["criar"] || words["fazer"] || words["transformar"] || words["converter"]) && (words["figurinha"] || words["figurinhas"] || words["sticker"]):
		return createIntent
	}
	return unknownIntent
}

func normalizeChat(text string) string {
	text = strings.Map(func(r rune) rune {
		switch r {
		case 'á', 'à', 'ã', 'â', 'ä':
			return 'a'
		case 'é', 'ê', 'è', 'ë':
			return 'e'
		case 'í', 'ì', 'î', 'ï':
			return 'i'
		case 'ó', 'ô', 'õ', 'ò', 'ö':
			return 'o'
		case 'ú', 'ù', 'û', 'ü':
			return 'u'
		case 'ç':
			return 'c'
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		if r >= '\u0300' && r <= '\u036f' {
			return -1
		}
		return ' '
	}, strings.ToLower(text))
	return strings.Join(strings.Fields(text), " ")
}
