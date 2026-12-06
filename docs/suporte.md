# Suporte pelo WhatsApp

**Status:** especificação para implementação. Hoje `5`/`suporte` informa um contato configurado; não registra chamados no painel.

## Fluxo no WhatsApp

1. Em chat privado, `5` ou `suporte` abre uma sessão de suporte. O bot explica:

   > **Fale com o suporte**<br>
   > Sua próxima mensagem de texto vai para a equipe de suporte do StickerMoney. Conte o que aconteceu e o que você esperava que acontecesse.<br>
   > Não envie senhas, CPF ou dados de cartão. Envie **0** para cancelar.

2. A próxima mensagem de texto não vazia vira um relato. O bot confirma **somente após salvar**: `✅ Recebemos seu relato! Protocolo: #123.` Não prometer prazo nem acompanhamento em tempo real.
3. `0` cancela sem salvar. A sessão vale para um único relato e expira após um prazo explícito (proposta inicial: 10 minutos). Se o bot reiniciar e perder a sessão, não encaminha mensagens sem que o usuário reabra o suporte.
4. No MVP, vídeo, áudio, foto e documento não são baixados nem anexados. O bot pede que a pessoa descreva o problema em texto ou envie `0`. Abrir, cancelar e relatar não reserva nem consome créditos.

## Caixa de entrada no painel privado

- Listar protocolo, data, resumo do relato e status: **Novo**, **Em análise** e **Resolvido**. Permitir filtrar por status e abrir o texto completo.
- Armazenar o identificador do chat e da conta do bot apenas para vincular o relato. Exibir ao operador só o necessário. Quando houver vínculo confiável, permitir consultar a referência de uma conversão ou pedido daquele chat; não associar automaticamente o último pedido a todo relato.
- Não copiar histórico, mídia, comprovantes ou dados de pagamento. Não registrar texto ou identificadores pessoais nos logs. Renderizar o relato como texto, nunca como HTML fornecido pelo usuário.
- Manter a tela na rede privada. Restringir o acesso à equipe antes de armazenar relatos reais; o painel atual não tem login próprio. Definir prazo de retenção e regras para backups antes de publicar.
- Fora do MVP: responder pelo próprio bot, aceitar anexos e acompanhar conversas de várias mensagens. Manter um canal alternativo se o bot estiver indisponível.

## Regras de roteamento e confiabilidade

- Suporte, loja e [criação avançada](edicao-stickers.md) não disputam a mesma mensagem. Uma sessão interativa por conta e chat. Enquanto o suporte aguarda um relato, a única escolha numérica reservada é `0`; os demais textos pertencem ao relato, não ao menu de compras.
- Deduplicar pelo identificador da mensagem, conta e chat. Uma reentrega não gera segundo protocolo, inclusive após reinício. Salvar o relato e sua identidade de origem na mesma transação. Se o banco falhar, informar que o relato não foi recebido e orientar a tentar novamente.
- Limitar comprimento do texto, número de sessões ativas e frequência de chamados por chat. Métricas úteis: volume por status, idade do chamado mais antigo e falhas de gravação, sem conteúdo do relato.

## Critérios de aceite

- A opção `5` avisa que a equipe lerá a próxima mensagem. Um texto válido gera um protocolo visível no painel, sem crédito consumido.
- `0`, expiração e anexos não criam chamado. Anexo durante o suporte não inicia conversão.
- Mensagens duplicadas ou simultâneas não criam protocolos duplicados para a mesma mensagem nem reabrem a sessão encerrada. Falha no banco não gera confirmação falsa.
- O painel não expõe relatos em rota pública; atualizações de status respeitam as proteções já usadas no painel. Relatos com marcação HTML aparecem como texto.
