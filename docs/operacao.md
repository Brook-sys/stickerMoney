# Operação

## Boas-vindas de anúncios

A frase “Olá! Posso ter mais informações sobre isso?” aciona uma apresentação com o teste grátis e uma prévia dos pacotes ativos. Nada é comprado até o usuário abrir a loja e escolher um pacote. Na campanha atual, os preços vigentes são metade dos preços anteriores: a mensagem mostra o dobro riscado, sem modificar a loja nem o checkout. Sem data definida, não anuncia prazo. Para configurar uma campanha com prazo e referências explícitas, use `STICKER_AD_PROMO_UNTIL` com prazo RFC3339 (incluindo fuso) e `STICKER_AD_PROMO_PRICES` com `créditos:preço_anterior:preço_atual` em centavos, separados por vírgula (exemplo de formato: `5:500:299`). Use apenas preços anteriores efetivamente praticados. O desconto só aparece antes do prazo e se o preço ativo do pacote corresponder ao preço promocional informado. Essas variáveis só controlam a mensagem: programe o fim da oferta separadamente caso os preços também devam mudar. Fora da promoção, a mensagem mostra os preços vigentes sem desconto riscado.

## Diagnósticos de figurinhas e piloto de compatibilidade

Se uma falha de criação ou envio for gravada em **Diagnósticos**, o bot informa no WhatsApp que registrou o problema para análise. Isso não abre um protocolo de suporte nem envia um alerta externo. Se a gravação falhar, o bot não afirma que registrou o problema.

No menu privado **Diagnósticos** (`/diagnostics`), filtre por período, gravidade, código e estágio (por exemplo `probe`, `webp`, `opus`, `audio_check`, `metadata`, `download`, `upload` ou `send`). A tela mostra até 200 registros por consulta, correlacionados por ID interno de job e tentativa. Os diagnósticos incluem códigos de causa e, quando disponíveis, contêiner, codecs, geometria, rotação, áudio, duração e tamanhos. Não armazenam telefone, mídia, texto do usuário, links nem mensagens brutas do FFmpeg. São gravados após a conclusão do job; falha no banco ou interrupção antes da observação pode deixar lacunas. Registros vencem após 30 dias e são removidos na próxima abertura do banco ou gravação de diagnóstico.

`STICKER_MEDIA_COMPATIBILITY=1` ativa o perfil piloto no bot. Com a flag desligada, continuam valendo o perfil e o envio anteriores; o catálogo continua coletando diagnósticos. O piloto detecta contêineres de uma lista fechada, tenta reduzir a qualidade do WebP e, se ainda não couber, faz uma última tentativa a 6 quadros por segundo, decodifica localmente o Ogg/Opus antes de enviar e inclui a referência do áudio no EXIF da figurinha. O perfil ampliado aceita vídeos de até 5 minutos; o perfil anterior mantém o limite de 3 minutos. São mantidos os limites de 16 MB de entrada, 5 s de saída, 500.000 bytes para WebP (estritamente abaixo) e 25 s por conversão. O perfil ainda exige trilhas de vídeo e áudio. Arquivos enviados como documento não entram no fluxo de vídeo.

Faça backup consistente antes de aplicar a migração do catálogo. Para voltar apenas o perfil, desligue a flag; para rodar uma versão que não reconhece a migração, restaure o backup em um volume separado. Antes de abrir o piloto, valide amostras no aparelho e no WhatsApp Web. Aceitação do envio e decodificação local não comprovam reprodução no aparelho, e o cliente não informa ao bot se o som de uma figurinha tocou. experimental

O bot, a fila SQLite, o painel e a loja podem ser exercitados antes de validar a figurinha em aparelhos reais. **Mantenha pagamentos reais desligados durante essa validação.** O transporte usa uma integração não oficial; não use o número principal nem aceite clientes nesta fase.

## Rodar o bot e a loja simulada

Use um volume local dedicado ao bot, com uma única instância escrevendo nele. A imagem não exige publicar portas para o WhatsApp. O exemplo usa a tag móvel `experimental`; fixe o digest ao reproduzir um teste. Se o pacote estiver privado, autentique o acesso ao GHCR antes de puxar a imagem. Use o [roteiro de pareamento](spike-whatsapp.md) para abrir o QR de forma privada.

```sh
docker volume create stickermoney-data
docker run --rm -it -v stickermoney-data:/app/data ghcr.io/brook-sys/stickermoney:experimental pair
docker run --rm -it --memory=512m --cpus=1 \
  -v stickermoney-data:/app/data --env-file .env \
  ghcr.io/brook-sys/stickermoney:experimental
```

A imagem inicia `serve` por padrão. Configure `STICKER_STATE_DIR` no ambiente para reutilizar uma sessão em um subdiretório do volume; sem essa variável, o padrão é `/app/data` na imagem. A opção `-state` tem precedência sobre a variável.

### Alternativa: parear por código

Em um terminal privado com acesso ao mesmo volume, com `serve` parado e o titular pronto para confirmar, execute `stickermoney pair-code -state /app/data -phone NUMERO_INTERNACIONAL`. Para evitar gravar o número no histórico do shell, também é possível fornecê-lo por `STICKER_PAIR_PHONE` somente para o processo de pareamento. Não configure esse valor como variável permanente da stack. O comando solicita um único código e o escreve na saída do terminal; não grave essa saída em logs nem compartilhe o código em canal público. Embora a biblioteca aguarde um evento interno de QR, o comando não cria imagem de QR. Não execute `pair` em paralelo nem apague uma sessão já vinculada.

No celular: **WhatsApp → Aparelhos conectados → Vincular um aparelho → Vincular com número de telefone** (o texto pode variar). Digite o código assim que ele aparecer. Se expirar, abra uma nova tentativa quando o titular estiver pronto. O código sai apenas em `stdout`; as etapas e a causa da falha saem em `stderr`. Para guardar o diagnóstico, use `umask 077` e redirecione **somente** `stderr` para um arquivo de acesso restrito; erros do provedor podem conter dados privados. O comando não grava o QR nem o código em logs. O comando espera até 45 segundos pelo login após o armazenamento local (dentro do limite total de 4 minutos). Só considere o vínculo concluído se ele terminar sem erro e o aparelho aparecer no celular.

Se um vínculo incompleto deixou uma sessão gravada, não apague nem reutilize esse banco para a próxima tentativa. Com `serve` e outras tentativas parados, crie um subdiretório novo de modo `0700` no volume e passe-o em `-state`. Cada tentativa deve usar um diretório novo; preserve os anteriores localmente, com acesso restrito. Se o novo vínculo for validado, aponte `serve` para o mesmo diretório validado e configure a allowlist antes de ativá-lo.

### Volume e ambiente

Volume recém-criado: para acessar o QR, use a área privada de administração do host ou prefira o bind mount do roteiro de pareamento. Não publique o QR, a sessão ou o diretório de dados. Se usar bind mount, dê ao UID 10001 acesso exclusivo de escrita. Não use volume de rede para SQLite.

Arquivo `.env` **local e não versionado**:

```dotenv
STICKER_ALLOWED_CHATS=SEU-CHAT-DE-TESTE@s.whatsapp.net
STICKER_PAYMENT=fake
```

Para chats entregues como `@lid`, configure o identificador exato de teste. `STICKER_ACCEPT_PUBLIC=1` abre a admissão para outros chats privados; deixe desabilitado no piloto. Grupos, mensagens próprias e mídia de visualização única são ignorados. `STICKER_SUPPORT` permite configurar o texto de contato. Não use opções de configuração reais em exemplos públicos.

Depois de parear, envie `menu`, uma saudação como `oi`, um vídeo próprio com som e consultas naturais como `quantos créditos eu tenho?`. O menu oferece atalhos numéricos de `1` a `5` e, com o editor avançado ligado, `6`. O bot também reconhece `saldo`, `status`, `comprar`, `suporte` e `cancelar`. Ele explica separadamente fotos, áudios, figurinhas e documentos recebidos. O atalho `3` ou o comando `comprar` abre a loja. Responda só com o número do pacote mostrado; `menu` sai da loja. A lista vale por 10 minutos no mesmo chat enquanto o bot não reiniciar. Se preço ou oferta mudou, o bot pede para reabrir a loja. Em `fake`, use o comando `comprar confirmar ...` gerado para o pedido no mesmo chat. Nenhuma chamada a provedor é feita no modo `fake`. Esse modo usa `simulated.db`; `mercadopago_test` usa `mercadopago-test.db`; o modo `off` (padrão) e o modo `mercadopago` usam `app.db`. **Não renomeie nem mescle os bancos.**

Cada vídeo é admitido individualmente. Em chegadas próximas, o bot resume até 30 mensagens por janela de 350 ms, por sequência contígua de vídeos do mesmo chat. As posições do resumo são relativas àquele grupo, não a um álbum oficial do WhatsApp. Vídeos rejeitados por saldo ou capacidade não são baixados. A fila limita a 120 jobs ativos e 512 MiB de mídia declarada (não de memória); cada chat tem apenas um job processando ao mesmo tempo. O consumidor de entrada usa um buffer de 128 mensagens e pode perder entradas acima desse limite ou antes da confirmação de admissão. Não trate silêncio como adesão à fila.

## Portainer: configuração simples

Use [`deploy/compose.portainer.yaml`](../deploy/compose.portainer.yaml) no editor da stack. Para uma atualização, preserve o volume, `STICKER_STATE_DIR` e `STICKER_ALLOWED_CHATS` da instalação. Configure em **Stacks → Editor → Environment variables**, não na tela de tokens da API do Portainer:

- **Painel sem login:** `STICKER_ADMIN_PRIVATE_HTTP=1`. Abra `http://localhost:18081` no host. Para outro aparelho, defina `STICKER_PANEL_BIND` com o IP privado do host e abra `http://IP-PRIVADO:18081`. Nunca use `0.0.0.0` no bind do **host** para esse modo. Qualquer pessoa que consiga chegar ao painel pode alterar configurações; use só uma rede confiável.
- **Bot sem cobrança:** `STICKER_PAYMENT=fake`, `STICKER_ENABLE_REAL_PAYMENTS=0`, `STICKER_ACCEPT_PUBLIC=0` e `HOOKDECK_REPLICAS=0`.
- **Mercado Pago de teste:** configure `STICKER_MP_TOKEN`, `STICKER_MP_WEBHOOK_SECRET` e `HOOKDECK_API_KEY` diretamente como variáveis da stack. Configure também `STICKER_MP_COLLECTOR_ID`, `STICKER_MP_WEBHOOK_URL` e `STICKER_WEBHOOK_ADDR=0.0.0.0:8080`. Com a origem e conexão prontas, use `STICKER_PAYMENT=mercadopago_test` e `HOOKDECK_REPLICAS=1`. Não mantenha as variantes `*_FILE` preenchidas ao mesmo tempo que as chaves diretas.

Variáveis de ambiente não são um cofre: quem tem acesso administrativo ao Portainer ou Docker pode ler seus valores. Não exporte os valores para o Git. Mantenha as credenciais e a seleção do ambiente fora do painel; use o painel para marca, pacotes, preços, créditos e pausa nas vendas. O modo de pagamento seleciona um banco diferente: alterações em `fake` não migram para o banco de teste.

## Painel privado com login (opcional)

Configure `STICKER_ADMIN_ADDR`, `STICKER_ADMIN_ORIGIN` (origem HTTPS exata) e `STICKER_ADMIN_PASSWORD_FILE` (arquivo privado montado no container; alternativa: `STICKER_ADMIN_PASSWORD`). Usuário: `admin`. Use senha aleatória, de pelo menos 16 caracteres. O processo não termina TLS: use um proxy privado que preserve `Host`, permita tráfego apenas na rede administrativa e seja o único caminho até o listener. Não mapeie o listener administrativo para a internet. Não sirva webhook e painel pelo mesmo endereço interno. No painel, **Marca das figurinhas** permite editar nome do pacote, autor e texto visível. Clique em **Salvar marca** para aplicar sem uma etapa separada de prévia. As configurações valem a partir da próxima conversão e são independentes em cada banco. A exibição de pacote e autor depende do cliente WhatsApp; esses dados não desenham texto no vídeo. Para ver uma marca na imagem, preencha **Marca visível na imagem** e envie um vídeo novo depois de salvar. Teste o texto visível, o áudio, os favoritos e o encaminhamento no celular.

No host, para ver o painel sem parear telefone, execute `stickermoney panel` com essas variáveis. O comando abre somente `simulated.db`, sem WhatsApp nem pagamentos; não o rode simultaneamente com `serve` usando o mesmo volume. O painel edita e versiona ofertas, pausa novas vendas, mostra métricas e simula custos sem alterar preços. A alteração não afeta pedidos que já congelaram preço e créditos. Valores de simulação não são tarifas de liquidação. As vendas simuladas aparecem como receitas simuladas no painel desse banco.

Em **Métricas**, escolha hoje, 7 ou 30 dias. Os gráficos mostram compras confirmadas e entregas grátis/pagas por dia; cada série tem escala própria. Os filtros de tentativas não alteram esses totais. O estado atual da fila e do bot é separado do histórico.

No **Simulador**, informe a tarifa da conta de energia (R$/kWh), a potência média durante o processamento (W), o tempo médio por figurinha (s) e o tamanho do pacote. A estimativa usa `W × s ÷ 3.600.000` kWh por figurinha. Para embutir outros custos, taxas de venda ou margem sobre o preço final, abra as opções adicionais. Sem esses valores, o preço sugerido cobre apenas a energia estimada. Meça a potência na tomada e o tempo representativo da operação; o cálculo não inclui automaticamente consumo ocioso, tentativas com falha, tarifas ou impostos.

As medições por tentativa registram espera, download, conversão, envio, tamanhos, CPU e pico RSS dos subprocessos locais quando disponíveis. CPU/RAM do container são observações separadas. Pico RSS não é RAM média nem GB-h medidos; transferência faturável depende da infraestrutura. Falhas antes de persistir o desfecho podem ficar sem telemetria. Os orçamentos iniciais de 128 MiB fixos + 192 MiB por worker orientam a configuração padrão; não são limites medidos. `STICKER_WORKERS` permite ajuste de 1 a 8, sujeito à memória reconhecida. O perfil FFmpeg inicial limita a saída a 5 s; o teste de 12 s continua pendente.

### Acesso privado com Tailscale

Se o host Docker já tiver Tailscale e HTTPS habilitados, use [o override de painel](../deploy/compose.panel-private.yaml). Ele publica só o listener administrativo no loopback do host, na porta `18081`. Escolha uma porta HTTPS livre no Tailscale Serve, confira a configuração existente antes de alterar o host e use, por exemplo, `tailscale serve --bg --https=8443 http://127.0.0.1:18081`. Não use Funnel. Configure `STICKER_PRIVATE_ADMIN_ORIGIN` com a origem exata informada pelo Serve (incluindo a porta se não for 443 e sem barra final). Restrinja o acesso no tailnet e teste login e confirmação de alterações pela URL privada. O proxy precisa preservar o Host externo; nunca retire a validação de origem do painel para contornar um proxy mal configurado.

## Mercado Pago de teste via Hookdeck

`STICKER_PAYMENT=mercadopago_test` usa `mercadopago-test.db`, não aceita admissão aberta nem a opção de Pix real, exige uma allowlist e usa somente o link `sandbox_init_point` em um domínio sandbox do Mercado Pago. Se o provedor não devolver um link de teste válido, o bot não oferece o link real. Para atualização de pedidos, a API precisa identificar o pagamento como de teste (`live_mode: false`). Só use credenciais da aba **Teste** da aplicação Checkout Pro; o prefixo do token não distingue os ambientes. A preferência de teste permite cartão de crédito para simular aprovação; a preferência de produção continua excluindo esse tipo de pagamento.

1. No Hookdeck, crie um projeto exclusivo para teste e uma Project API Key. No projeto, crie a conexão abaixo e copie a URL HTTPS da origem. Não transforme o evento: preserve `data.id`, `x-request-id` e `x-signature`.
   ```sh
   hookdeck connection create --name stickermoney-mp-test-cli \
     --source-name stickermoney-mp-test --source-type WEBHOOK \
     --destination-name stickermoney-mp-test-local --destination-type CLI \
     --destination-cli-path /webhook/pix
   ```
2. No Mercado Pago configure **Webhooks → Teste → Pagamentos** com essa URL. Guarde o token de teste do vendedor e a assinatura do webhook em arquivos privados. O comprador de teste é outra conta; suas credenciais não entram no container.
3. Use [o override de Compose](../deploy/compose.hookdeck-test.yaml) sobre a configuração existente. No Portainer, combine as duas definições na mesma stack se o editor aceitar apenas um manifesto. Preserve o `command`, o volume de sessão e a imagem fixada do bot. Configure variáveis de caminho, o `@lid` já autorizado e o ID numérico do vendedor de teste. Os três arquivos são montados como somente leitura e devem ser legíveis pelo UID 10001; os valores nunca entram no YAML. O sidecar não publica portas nem recebe acesso ao socket do Docker. Para uso administrativo, mantenha o painel em uma rota HTTPS privada separada; nunca encaminhe o painel pelo Hookdeck.
4. Teste a entrega separadamente: em **Webhooks → Simular**, escolha a URL de teste e o evento **Pagamentos**. Confira o recebimento no Hookdeck e o encaminhamento ao bot. Segundo a [documentação do Checkout Pro via Preferences API](https://www.mercadopago.com.br/developers/pt/docs/checkout-pro-preferences/payment-notifications), pagamentos criados com credenciais de teste não enviam notificações. A simulação comprova a entrega, não a aprovação de uma compra nem a concessão de créditos.
5. Teste a aprovação em uma nova compra pelo link sandbox, em janela anônima, com a [conta de teste do comprador](https://www.mercadopago.com.br/developers/pt/docs/checkout-pro-preferences/integration-test/introduction). Se o login pedir um código de seis dígitos, consulte **Suas integrações → Sua aplicação → Contas de teste**. Use apenas um [cartão de crédito de teste oficial](https://www.mercadopago.com.br/developers/pt/docs/checkout-pro-preferences/integration-test/test-purchases), por exemplo, Mastercard `5480 8328 0103 3311`, código de segurança `123`, validade `11/30`, titular `APRO` e CPF de teste `12345678909`. O cenário `CONT` simula pagamento pendente, que não deve gerar saldo. O teste de cartão não comprova aprovação Pix.
6. Se tiver o ID numérico do pagamento de teste, pare o bot e execute `stickermoney reconcile -payment-id ID` com o mesmo banco e as mesmas credenciais de teste. Confira que um pagamento aprovado gera créditos uma única vez mesmo ao repetir a consulta, e que um pagamento pendente não gera créditos. A conciliação não substitui o teste de entrega do webhook.

O encaminhamento depende do CLI conectado ao projeto. Após reinício, confira o status da conexão e se há eventos pendentes no Hookdeck. Limite o acesso e a retenção desses eventos no projeto de teste.

### Preparar a stack sem credenciais

Em um deploy preparado no Portainer, mantenha `STICKER_PAYMENT=fake`, `STICKER_ADMIN_ADDR` vazio e `HOOKDECK_REPLICAS=0` até preencher os arquivos e origens. Os mounts de segredos apontam para `/dev/null` enquanto o operador não preencher os caminhos reais. Os segredos não devem ser colados como valores no Portainer: configure apenas caminhos absolutos dos arquivos privados no host. Se preferir, habilite primeiro só o painel, configure a marca e deixe o pagamento em `fake`. Para o teste do provedor, prepare a origem e conexão no Hookdeck, cadastre a URL em **Webhooks → Teste** e só então mude para `mercadopago_test` e suba uma réplica do encaminhador. Desative o encaminhador e volte a `fake` se o teste precisar ser interrompido; os bancos permanecem separados.

### Checkout Pro via Orders no sandbox

No Portainer, mantenha `STICKER_PAYMENT=mercadopago_test`, `STICKER_ENABLE_REAL_PAYMENTS=0` e `HOOKDECK_REPLICAS=1`. Defina `STICKER_MP_API=orders` para que novas compras abram o checkout hospedado via `/v1/orders`. O mesmo banco de teste e o mesmo volume são preservados. O bot não restringe os meios que o checkout pode exibir e não volta a criar Preferências se Orders falhar.

Em **Mercado Pago → Webhooks → Teste**, marque **Order (Mercado Pago)** na mesma URL do Hookdeck. Mantenha **Pagamentos (legacy)** marcado enquanto houver links antigos de Preferências para conciliar. O bot aceita os dois tópicos, verifica a assinatura e consulta a API correspondente; ignora o status enviado no corpo do webhook. Reversões de Orders exigem revisão manual. Não altere a configuração de produção.

Abra uma compra nova com `3` e o número do pacote. Para [o teste com cartão em Orders](https://www.mercadopago.com.br/developers/pt/docs/checkout-pro-orders/integration-test/test-purchase-with-card), use uma janela anônima sem sessão do Mercado Pago. Se for solicitado, informe um e-mail válido; não é necessário entrar como comprador de teste. Use cartão de teste com titular `APRO`. Se a compra for aprovada, confira se houve entrega pelo Hookdeck e se `saldo` aumentou uma única vez. Se o provedor não emitir o evento, a ferramenta offline `stickermoney reconcile -payment-id ID` também aceita o ID `ORDTST…` com Orders ativo. Um Pix direto de teste da Checkout API é diferente do link hospedado do Checkout Pro; a existência de uma API Pix não garante a opção Pix nesse link.

## Implantação gradual: figurinha, suporte e catálogo

Antes de atualizar a imagem, faça backup consistente do banco de aplicação e confirme que ele pode ser restaurado. A atualização avança o esquema; a imagem anterior não abre o banco migrado. Não restaure um backup antigo por cima de pedidos/saldos novos sem reconciliá-los. Preserve imagem fixada por digest, volume de dados, sessão do WhatsApp e configuração de pagamento.

1. Atualize sem as novas flags. Confira inicialização, WhatsApp, compras e o catálogo somente leitura. As flags são independentes e ficam desligadas se ausentes.
2. Habilite `STICKER_TRANSPARENT_STICKERS=1` e valide com um vídeo em retrato e outro deitado, nos temas claro e escuro, com som. Se falhar, desligue a flag sem reverter o banco. Só então use `STICKER_ADVANCED_EDITOR=1` para incluir `6`/`editar`.
3. Confirme acesso exclusivo ao painel e política de retenção antes de usar `STICKER_SUPPORT_INBOX=1`. Teste entrar com `5`, cancelar com `0`, criar um relato sem dados pessoais e encontrá-lo em **Suporte**.
4. Faça novo teste de acesso ao painel antes de `STICKER_ADMIN_CREDIT_WRITES=1`. Verifique um ajuste autorizado em conta de teste e a remoção da mesma cortesia, sem tocar em compras ou reservas. `STICKER_CATALOG_PHOTOS=1` busca miniatura sob demanda na ficha quando o WhatsApp permite; não armazena foto.

Se o processo cair depois de registrar a mensagem de entrada, mas antes de admitir o vídeo, peça que o usuário confira `4` e reenvie o arquivo caso não haja pedido. Não reprocessamos reentrega da mesma mensagem: ela poderia ser um anexo que foi ignorado durante suporte ou um vídeo cujo editor expirou.

## Pagamentos reais: Checkout Pro via Orders

Use `STICKER_MP_API=orders`, a credencial de **Produção** e o User ID da conta vendedora (não o Client ID da aplicação). Cadastre **Order (Mercado Pago)** em **Webhooks → Produção** com a URL e assinatura correspondentes. Valide o acesso do servidor à API e a entrega assinada antes de anunciar a loja. Para um piloto fechado, mantenha `STICKER_ACCEPT_PUBLIC=0` e uma allowlist. Para abrir as compras a todos os chats privados, defina `STICKER_ACCEPT_PUBLIC=1` e deixe `STICKER_ALLOWED_CHATS` vazio; esse fluxo exige Orders de produção, além de `STICKER_ENABLE_REAL_PAYMENTS=1`. Grupos continuam excluídos. Os modos fake e sandbox continuam fechados. O modo real usa `app.db`; saldos e ajustes do sandbox não são migrados. O comando de conciliação aceita o ID `ORD…` da ordem real, e possíveis estornos de Orders exigem revisão manual.

Somente depois da validação manual de dispositivos e da conta recebedora: configure `STICKER_PAYMENT=mercadopago`, `STICKER_ENABLE_REAL_PAYMENTS=1`, uma lista de chats de teste, `STICKER_MP_COLLECTOR_ID`, `STICKER_MP_TOKEN_FILE`, `STICKER_MP_WEBHOOK_SECRET_FILE`, `STICKER_WEBHOOK_ADDR` e `STICKER_MP_WEBHOOK_URL`. Use no proxy uma rota HTTPS pública **apenas** para `POST /webhook/pix`. O bot não restringe os meios de pagamento em teste nem em produção; confira no checkout quais opções o Mercado Pago disponibiliza para a conta. O crédito é concedido por pagamento aprovado, do recebedor configurado, com moeda, valor e pedido verificados via API, não pelo conteúdo do webhook.

Na primeira aprovação conciliada pelo webhook, o bot tenta avisar no chat privado do pedido quantos créditos foram comprados, somente após gravar o saldo. Repetir o webhook não repete a mensagem. Se o envio falhar ou o processo reiniciar entre gravar e avisar, o saldo permanece disponível pelo menu `2`, mas a mensagem não é reenviada automaticamente. O comando offline `stickermoney reconcile -payment-id ID` reconsulta um pagamento conhecido com as mesmas credenciais e não envia mensagem. Não há descoberta automática de pagamentos sem webhook nem devolução financeira automática. Um estorno de pagamento confirmado é registrado, mas não recolhe créditos usados ou disponíveis. Antes do piloto, valide privacidade dos dados exibidos, tarifas, comportamento do Pix e procedimento de estorno/contestação. Não prometa Pix exclusivo nem adesão automática do provedor.

## Recuperação e troca do conversor

Reinícios podem recuperar conversões interrompidas. Um envio interrompido após a intenção persistida não é repetido automaticamente; a reserva permanece. Com o serviço parado, um operador autorizado pode usar `stickermoney resolve -job ID -result delivered` se verificou a entrega, ou `-result release` para devolver a reserva sem reenviar. O modo de pagamento do comando deve selecionar o mesmo banco. `stickermoney uncertain` lista até 100 reservas incertas, sem exibir contatos. Não copie identificadores internos para tickets públicos. Faça backup consistente do SQLite e da sessão, com acesso restrito.

Para trocar o encoder, implemente `bot.Converter` e substitua a composição em `cmd/stickermoney/app.go`. O contrato atual entrega WebP animado + áudio Opus. Se o formato nativo exigir outro empacotamento, troque também o adapter `bot.Transport` (payload em `transport.go` e `soundMessage`), preservando o resultado de entrega `Sent`, `NotSent` ou `Unknown`. O banco, os créditos, o painel e a loja não dependem desses codecs. O comando `serve -allow CHAT` continua sendo apenas o spike antigo, sem usar o fluxo completo.
