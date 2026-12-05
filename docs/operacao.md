# Operação experimental

O bot, a fila SQLite, o painel e a loja podem ser exercitados antes de validar a figurinha em aparelhos reais. **Mantenha pagamentos reais desligados durante essa validação.** O transporte usa uma integração não oficial; não use o número principal nem aceite clientes nesta fase.

## Rodar o bot e a loja simulada

Use um volume local dedicado ao bot, com uma única instância escrevendo nele. A imagem não exige publicar portas para o WhatsApp. O exemplo usa a tag móvel `experimental`; fixe o digest ao reproduzir um teste. Se o pacote estiver privado, autentique o acesso ao GHCR antes de puxar a imagem. Use o [roteiro de pareamento](spike-whatsapp.md) para abrir o QR de forma privada.

```sh
docker volume create stickermoney-data
docker run --rm -it -v stickermoney-data:/app/data ghcr.io/brook-sys/stickermoney:experimental pair
docker run --rm -it --memory=512m --cpus=1 \
  -v stickermoney-data:/app/data --env-file .env \
  ghcr.io/brook-sys/stickermoney:experimental serve
```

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

Depois de parear, envie `ajuda`, `saldo`, `comprar` e um vídeo próprio com som. O comando `comprar` lista os códigos versionados; `comprar dez:1` abre uma compra fictícia enquanto essa for a versão corrente. Envie o comando `comprar confirmar ...` gerado para esse pedido no mesmo chat. Nenhuma chamada a provedor é feita no modo `fake`. Esse modo usa `simulated.db`; o modo `off` (padrão) e o modo `mercadopago` usam `app.db`. **Não renomeie nem mescle os bancos.**

Cada vídeo é admitido individualmente. Em chegadas próximas, o bot resume até 30 mensagens por janela de 350 ms, por sequência contígua de vídeos do mesmo chat. As posições do resumo são relativas àquele grupo, não a um álbum oficial do WhatsApp. Vídeos rejeitados por saldo ou capacidade não são baixados. A fila limita a 120 jobs ativos e 512 MiB de mídia declarada (não de memória); cada chat tem apenas um job processando ao mesmo tempo. O consumidor de entrada usa um buffer de 128 mensagens e pode perder entradas acima desse limite ou antes da confirmação de admissão. Não trate silêncio como adesão à fila.

## Painel privado

Configure `STICKER_ADMIN_ADDR`, `STICKER_ADMIN_ORIGIN` (origem HTTPS exata) e `STICKER_ADMIN_PASSWORD_FILE` (arquivo privado montado no container; alternativa: `STICKER_ADMIN_PASSWORD`). Usuário: `admin`. Use senha aleatória, de pelo menos 16 caracteres. O processo não termina TLS: use um proxy privado que preserve `Host`, permita tráfego apenas na rede administrativa e seja o único caminho até o listener. Não mapeie o listener administrativo para a internet. Não sirva webhook e painel pelo mesmo endereço interno.

No host, para ver o painel sem parear telefone, execute `stickermoney panel` com essas variáveis. O comando abre somente `simulated.db`, sem WhatsApp nem pagamentos; não o rode simultaneamente com `serve` usando o mesmo volume. O painel edita e versiona ofertas, pausa novas vendas, mostra métricas e simula custos sem alterar preços. A alteração não afeta pedidos que já congelaram preço e créditos. Valores de simulação não são tarifas de liquidação. As vendas simuladas aparecem como receitas simuladas no painel desse banco.

As medições por tentativa registram espera, download, conversão, envio, tamanhos, CPU e pico RSS dos subprocessos locais quando disponíveis. CPU/RAM do container são observações separadas. Pico RSS não é RAM média nem GB-h medidos; transferência faturável depende da infraestrutura. Falhas antes de persistir o desfecho podem ficar sem telemetria. Os orçamentos iniciais de 128 MiB fixos + 192 MiB por worker orientam a configuração padrão; não são limites medidos. `STICKER_WORKERS` permite ajuste de 1 a 8, sujeito à memória reconhecida. O perfil FFmpeg inicial limita a saída a 5 s; o teste de 12 s continua pendente.

## Pix real: habilitação explícita, não validada ao vivo

Somente depois da validação manual de dispositivos e da conta recebedora: configure `STICKER_PAYMENT=mercadopago`, `STICKER_ENABLE_REAL_PAYMENTS=1`, uma lista de chats de teste, `STICKER_MP_COLLECTOR_ID`, `STICKER_MP_TOKEN_FILE`, `STICKER_MP_WEBHOOK_SECRET_FILE`, `STICKER_WEBHOOK_ADDR` e `STICKER_MP_WEBHOOK_URL`. Use no proxy uma rota HTTPS pública **apenas** para `POST /webhook/pix`. Confirme que Pix está disponível no checkout da conta; exclusões não garantem Pix como única opção. O crédito é concedido por pagamento aprovado, do recebedor configurado, com moeda, valor e pedido verificados via API, não pelo conteúdo do webhook.

O comando offline `stickermoney reconcile -payment-id ID` reconsulta um pagamento conhecido com as mesmas credenciais. Não há descoberta automática de pagamentos sem webhook nem devolução financeira automática. Um estorno de pagamento confirmado é registrado, mas não recolhe créditos usados ou disponíveis. Antes do piloto, valide privacidade dos dados exibidos, tarifas, comportamento do Pix e procedimento de estorno/contestação. Não prometa Pix exclusivo nem adesão automática do provedor.

## Recuperação e troca do conversor

Reinícios podem recuperar conversões interrompidas. Um envio interrompido após a intenção persistida não é repetido automaticamente; a reserva permanece. Com o serviço parado, um operador autorizado pode usar `stickermoney resolve -job ID -result delivered` se verificou a entrega, ou `-result release` para devolver a reserva sem reenviar. O modo de pagamento do comando deve selecionar o mesmo banco. `stickermoney uncertain` lista até 100 reservas incertas, sem exibir contatos. Não copie identificadores internos para tickets públicos. Faça backup consistente do SQLite e da sessão, com acesso restrito.

Para trocar o encoder, implemente `bot.Converter` e substitua a composição em `cmd/stickermoney/app.go`. O contrato atual entrega WebP animado + áudio Opus. Se o formato nativo exigir outro empacotamento, troque também o adapter `bot.Transport` (payload em `transport.go` e `soundMessage`), preservando o resultado de entrega `Sent`, `NotSent` ou `Unknown`. O banco, os créditos, o painel e a loja não dependem desses codecs. O comando `serve -allow CHAT` continua sendo apenas o spike antigo, sem usar o fluxo completo.
