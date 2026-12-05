# Prova técnica — figurinha com áudio

Este roteiro usa o comando antigo `serve -allow`, isolado da [operação do bot completo](operacao.md).

Protótipo para um número dedicado e **um chat privado de teste**. Não é um bot comercial. Não tem fila durável, cobrança, créditos ou painel. Não usar com clientes. A conexão usa WhatsMeow, que não é integração oficial; verificar as regras aplicáveis antes de usar. Não foi identificada uma rota oficial documentada para enviar este formato; isso não prova que nenhuma exista.

## Teste local sem WhatsApp

Com Go compatível com `go.mod`, compilador C, FFmpeg e ffprobe no PATH:

```sh
REQUIRE_FFMPEG=1 go test ./...
go run ./cmd/stickermoney convert -input SEU-VIDEO.mp4 -output out
```

O conversor gera `sticker.webp` e `audio.ogg`. Isso prova apenas a conversão. O perfil experimental usa até 5 s, 16 MiB de entrada, 512 × 512 e arquivos MP4/MOV. Não são limites oficiais. O áudio e a animação são enviados como uma única mensagem no modo WhatsApp.

## Teste manual com container

A CI publica `ghcr.io/brook-sys/stickermoney:experimental` para teste. Se o pacote estiver privado, autentique o acesso ao GHCR antes do pull. Para reprodução de uma versão, prefira a tag `sha-<commit-completo>` ou o digest. Os exemplos pressupõem um diretório `./data` exclusivo, gravável pelo UID 10001 e com acesso restrito ao operador. Nunca publique o QR ou o banco de sessão.

```sh
docker run --rm -it --mount type=bind,src="$(pwd)/data",dst=/app/data \
  ghcr.io/brook-sys/stickermoney:experimental pair
docker run --rm -it --mount type=bind,src="$(pwd)/data",dst=/app/data \
  ghcr.io/brook-sys/stickermoney:experimental serve -allow 'NUMERO-DE-TESTE@s.whatsapp.net'
```

Durante `pair`, abra `data/pair.png` em ambiente privado e escaneie com o aparelho dedicado. O arquivo é removido na saída normal. Se a conta entregar a identidade de chat como LID, use o `@lid` conhecido do contato de teste; não habilite aceitação ampla para contornar o filtro. Não execute duas instâncias com a mesma sessão.

1. Envie um vídeo próprio curto com fala identificável, diretamente no privado.
2. Verifique que chegou uma única figurinha nativa, com fala inteligível e sincronizada.
3. Favorite, reenvie dos favoritos e encaminhe para outro contato de teste. Em cada destino, confira se o som continua presente.
4. Repita nos aparelhos/versões que se pretende suportar. Registre versão da imagem, Android/iOS, versão do app, duração de entrada e resultado de cada passo. Não registre número ou IDs pessoais em resultados públicos.

**Status:** compatibilidade em aparelhos reais ainda pendente. Um envio aceito pelo transporte não prova reprodução. O protótipo mantém só um item em espera, pode descartar excedentes e não repete automaticamente um envio incerto. Não avançar para cobrança com base neste teste local.
