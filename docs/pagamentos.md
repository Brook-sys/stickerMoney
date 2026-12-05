# Pagamentos e privacidade

## Decisões

- Priorizar Pix com confirmação automática.
- Buscar operação elegível para pessoa física/CPF.
- KYC não é impedimento absoluto; praticidade e proteção de dados também importam.
- Planejar possibilidade de mais de um gateway, sem obrigação de lançar todos simultaneamente.
- Mercado Pago e NuPay são candidatos mencionados pelo responsável.
- Avaliação de PayGate adiada.

**Primeira opção a validar: Mercado Pago Checkout Pro por CPF, com Pix.** A [página pública de Checkout](https://www.mercadopago.com.br/ferramentas-para-vender/check-out) anuncia Pix a 0,99%; confirmar na conta elegibilidade, tarifa efetiva, eventual piso, cobrança de R$ 3,00 e dados do recebedor exibidos. Efí é a alternativa. Não pressupor que NuPay seja equivalente a uma API Pix ou tenha contratação direta compatível com este negócio.

## Necessidade de privacidade

A preocupação principal é reduzir exposição e uso indevido de dados pessoais. Separar:

1. Dados fornecidos ao provedor para cadastro e verificação.
2. Dados apresentados ao pagador no checkout, comprovante e aplicativo bancário.
3. Dados armazenados pelo bot.
4. Dados necessários para obrigações legais e atendimento ao consumidor.

Não prometer anonimato. Conferir o que aparece em cada fluxo, idealmente por teste de pagamento controlado após aprovação. Não tentar esconder identificação exigida por lei ou pelo arranjo de pagamento.

## Matriz de avaliação

Preencher com condições oficiais, data de consulta e, quando necessário, confirmação do suporte.

| Critério | Mercado Pago | NuPay | Outros candidatos |
|---|---|---|---|
| Cadastro como pessoa física | A verificar | A verificar | A verificar |
| Adequação ao serviço digital | A verificar | A verificar | A verificar |
| Pix e contratação/API disponível | A verificar | A verificar | A verificar |
| Taxa, piso e valor mínimo | A verificar | A verificar | A verificar |
| Confirmação automática e consulta de status | A verificar | A verificar | A verificar |
| Dados exibidos ao comprador | A verificar | A verificar | A verificar |
| Prazo, saque e retenções | A verificar | A verificar | A verificar |
| Reembolso e contestação | A verificar | A verificar | A verificar |
| Cartão e custo adicional | A verificar | A verificar | A verificar |

Não usar comparativos de concorrentes como confirmação final de tarifas.

## Requisitos técnicos propostos

- Pedido interno com pacote, valor em centavos e versão da oferta registrados antes da cobrança.
- Associar cobrança ao usuário correto sem depender de comprovante ou nome do pagador.
- Confirmar status e autenticidade pelos mecanismos documentados do provedor.
- Não liberar saldo por captura de tela, retorno do navegador ou mensagem do cliente.
- Processar notificações duplicadas sem duplicar créditos.
- Conciliar notificações perdidas e pagamentos após expiração do pedido.
- Manter histórico auditável de concessão e consumo de créditos.
- Alternância de gateway não pode cobrar o mesmo pedido duas vezes automaticamente.
- Comportamento explícito para reembolsos e créditos já usados.

A abordagem de múltiplos gateways deve manter o saldo interno independente do provedor. Detalhes de arquitetura ainda serão definidos.

## Proteção de dados

- Não armazenar dados completos de cartão no bot; avaliar checkout hospedado quando cartão entrar no escopo.
- Não pedir documentos pelo WhatsApp para liberar créditos sem necessidade demonstrada.
- Minimizar dados de pagamento em logs e restringir acesso a painel e backups.
- Segredos e sessões apenas em configuração local protegida, nunca em documentos versionados.
- Política de privacidade deve cobrir telefone/identificador, mídia, pagamentos, retenção e fornecedores.
- Avaliar obrigações de privacidade, consumo e tributação com orientação qualificada quando necessário. Operar por CPF não elimina essas obrigações.
