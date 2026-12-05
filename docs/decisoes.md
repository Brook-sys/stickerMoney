# Registro de decisões

Registro inicial: 2026-12-04.

## Estados

- **Aprovado:** explicitamente escolhido pelo responsável pelo produto.
- **Diretriz aprovada, detalhes pendentes:** direção escolhida, mas parâmetros ainda não fechados.
- **Proposta:** recomendação para discussão, sem aprovação final.
- **Hipótese:** precisa de evidência técnica ou comercial.
- **Adiado:** fora da prioridade atual; não significa rejeição definitiva.

## Decisões aprovadas

| ID | Tema | Decisão | Observações |
|---|---|---|---|
| D01 | Produto | Receber um vídeo e devolver uma figurinha nativa de WhatsApp com o áudio original. | Não substituir silenciosamente por vídeo comum ou por figurinha e áudio separados. Compatibilidade precisa ser testada. |
| D02 | Público | Público brasileiro interessado principalmente em memes. | Comunicação em português brasileiro e preços em reais. |
| D03 | Canal | Atendimento apenas em conversas privadas. | Grupos fora do escopo inicial. |
| D04 | Gratuidade | Oferecer somente 2 figurinhas com áudio grátis na experimentação inicial. | Não foi aprovada renovação diária ou mensal. Identificação e prevenção de abuso pendentes. |
| D05 | Modelo comercial | Vender pacotes de créditos com desconto progressivo por quantidade. | Sem assinatura ou promessa de uso ilimitado na primeira proposta. |
| D06 | Pacote de entrada | Referência de 10 criações por aproximadamente R$ 3. | R$ 2,99 versus R$ 3,00 ainda deve ser fechado; condicionado à análise das taxas e custos. |
| D07 | Pagamentos | Priorizar Pix com integração simples e confirmação automática. | Cartão é possibilidade posterior, não requisito bloqueante do primeiro teste. |
| D08 | Gateways | Planejar suporte a mais de um gateway. | Não exige integrar todos no lançamento. Mercado Pago e NuPay são candidatos a avaliar, não escolhas técnicas confirmadas. |
| D09 | PayGate | Deixar a avaliação para depois. | Não integra a prioridade do MVP. |
| D10 | Cadastro | Avaliar alternativas que permitam operar como pessoa física/CPF. | Não presumir elegibilidade antes de verificar condições do fornecedor. |
| D11 | Privacidade | Minimizar exposição de dados pessoais ao comprador e riscos de uso indevido desses dados. | KYC no fornecedor é aceitável como opção; não confundir cadastro com dados exibidos no checkout. |
| D12 | Investimento | Minimizar gasto adicional e aproveitar infraestrutura já disponível. | Número dedicado será providenciado. Não registrar detalhes reais de infraestrutura nesta base. |
| D13 | Aquisição | Começar com divulgação orgânica. | Canais e campanhas ainda não definidos. |
| D14 | Integração WhatsApp | Considerar integração não oficial, aceitando avaliar seus riscos. | Não significa biblioteca escolhida nem garantia de estabilidade ou de permissão pelo WhatsApp. |

## Diretrizes com detalhes pendentes

- Fluxo geral aceito: enviar vídeo → experimentar gratuitamente → comprar créditos → receber novas conversões pelo chat.
- Tabela exemplificada de R$ 2,99/10, R$ 5,99/30 e R$ 9,99/60 foi bem recebida como referência, mas **não é tabela final aprovada para publicação**.
- Atendimento privado com controle de ritmo. Foi mencionada a possibilidade de delays para reduzir detecção; **isso não deve virar promessa de indetectabilidade ou de proteção contra banimento**. Limites e filas devem ser definidos por estabilidade, experiência e regras aplicáveis, sem técnicas de evasão.

## Não decidido

Validação do adaptador WhatsApp, driver SQLite, elegibilidade e tarifas efetivas do Checkout Pro, política de validade de créditos, reembolso, limites de vídeo, retenção, prazo de entrega e detalhes de identificação do usuário. A stack Go + Docker, o corte automático com aviso, os lotes e o painel privado estão registrados na [especificação técnica](implementacao.md).

## Histórico

| Data | Registro |
|---|---|
| 2026-12-04 | Base inicial criada a pedido do responsável, consolidando a conversa de planejamento. Nenhuma implementação iniciada. |
