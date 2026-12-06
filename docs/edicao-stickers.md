# Enquadramento e criação avançada de figurinhas

**Status:** especificação para implementação. Hoje `internal/media/convert.go` mantém a proporção e completa o quadro de 512 × 512 com preto. Faixas que já estão gravadas no vídeo são um problema distinto.

## Entrega 1 — criação simples sem borda preta adicionada

Quem manda um vídeo diretamente recebe a figurinha sem menu nem confirmação adicional, inclusive no fluxo de lotes. Preservar proporção e enquadramento, sem esticar ou cortar; completar o espaço restante com transparência. Posicionar a marca opcional dentro da área visível do vídeo, não na margem. Faixas já presentes no original ficam intactas no modo simples.

Preservar áudio, metadados de pacote e autor, perfil atual de até 5 s com aviso de truncamento, limites de saída e regras de fila e créditos. A mudança não altera os limites de admissão nem permite baixar mídia de um pedido recusado.

## Entrega 2 — criação avançada opcional

Uma opção **Criação avançada** no menu e o comando `editar` iniciam uma sessão para **um vídeo**. Depois de receber o vídeo, apresentar:

> **Como você quer sua figurinha?**<br>
> **1** — Preencher o quadrado *(recorte central; pode cortar as bordas do vídeo)*<br>
> **2** — Manter o vídeo inteiro *(sem corte; margens transparentes se necessário)*<br>
> **0** — Cancelar

- **1:** preencher sem deformar, cortando o excedente no centro. Não habilitar por padrão: pode cortar rostos e legendas. **2:** gerar sem edição, com a mesma aparência do modo simples.
- Guardar apenas a referência do vídeo e os dados necessários até a escolha; não baixar nem reservar crédito antes da admissão. Se a referência expirar ou o bot reiniciar sem a sessão, pedir reenvio. Sessão com prazo (proposta inicial: 10 minutos) e limite de sessões ativas.
- Só reservar crédito após a escolha e quando houver saldo e capacidade. Cliques, mensagens repetidas ou concorrentes não podem criar dois jobs para o mesmo vídeo. Cancelamento e expiração não consomem crédito.
- A sessão termina após gerar, cancelar ou expirar; o próximo vídeo direto volta ao modo simples. Não substituir silenciosamente o vídeo pendente. Números do editor valem apenas na sessão ativa, sem colisões com a loja ou o [suporte](suporte.md). Não incluir prévia automática no MVP.

## Entrega futura — remover faixas gravadas no original

Opção explícita no modo avançado, não um filtro automático no fluxo simples. Avaliar detecção conservadora de faixas escuras uniformes e persistentes em vários quadros do trecho final. Se a detecção for incerta, preservar o enquadramento e avisar. Validar cenas escuras, legendas perto da borda e vídeos que mudam de enquadramento. Só considerar prévia ou ajuste de posição se o recorte central não atender aos casos reais.

## Critérios de aceite e validação

- Comparar retrato, paisagem, quadrado e vídeo com rotação registrada pelo celular. Inspecionar transparência em vários quadros no modo simples; no recorte, provar que o quadrado é preenchido sem esticar.
- Verificar no WhatsApp, em tema claro e escuro: margem realmente transparente, animação, áudio, marca opcional e metadados preservados. O arquivo local por si só não prova a aparência no aplicativo.
- Cobrir abaixo, no limite e acima de 5 s; verificar que áudio e vídeo usam o mesmo trecho e que o aviso aparece quando aplicável.
- Medir tamanho de saída, p95 de conversão e memória de pico com a mesma amostra antes e depois. Comparar rejeições por tamanho e comportamento em lote; revisar regressões antes de publicar.
- Exercitar envio direto, editor, cancelamento, expiração, repetição de escolha, fila cheia e falta de saldo. Nenhum efeito sobre pacotes, compras ou painel público.
