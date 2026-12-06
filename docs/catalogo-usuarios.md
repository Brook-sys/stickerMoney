# Catálogo de usuários e gestão de créditos

**Status:** especificação para implementação. Funcionalidade exclusiva do painel privado do StickerMoney; não haverá comandos de consulta administrativa nem de ajuste de saldo pelo WhatsApp. O painel é operado apenas pelo dono: não há papéis de equipe nem cadastro de operadores neste escopo.

## Lista e ficha do usuário

Adicionar a tela **Usuários** ao painel. A lista é paginada e mostra nome de exibição, identificação disponível, foto ou iniciais, saldo disponível, figurinhas entregues, mensagens recebidas, gasto real líquido e última atividade. A ficha detalha saldo por origem, reservas ativas, compras, estornos registrados e histórico de ajustes manuais. Relatos de [suporte](suporte.md) podem ser vinculados pelo mesmo usuário numa etapa posterior, sem copiar seus textos para a listagem.

- **Entrada automática no catálogo:** criar ou localizar o cadastro na primeira mensagem recebida de um usuário em chat privado aceito pelo bot, antes de decidir a ação. Um simples `oi` já inclui a pessoa na lista, mesmo que ela nunca crie figurinha, compre ou abra um chamado. Não cadastrar a partir de grupos, status ou mensagens do próprio bot. O cadastro não consome créditos nem altera as regras das gratuidades.

- Buscar por identificador interno, número quando conhecido, ou nome/username quando disponível. Não exigir telefone, não inventá-lo a partir de um identificador opaco e não usar nome ou foto como chave. A identidade interna já distingue a conta do bot e o chat; não fundir cadastros nem transferir créditos com base em nomes parecidos. Um número mascarado na lista e visível na ficha, quando necessário, é o padrão proposto.
- Exibir foto de perfil apenas se estiver disponível pelo acesso normal do bot. Respeitar as configurações de privacidade e usar iniciais se não houver acesso. Implementar como etapa posterior: carregar sob demanda, de preferência só na ficha inicialmente, sem arquivar fotos permanentemente nem fazer uma consulta ao WhatsApp por linha da listagem. Se houver cache, usar prazo curto e não servir foto antiga indefinidamente após perda de acesso.
- Filtros iniciais: **Todos**, **Pagantes** e **Não pagantes**. Ordenação por gasto líquido, figurinhas entregues, mensagens e última atividade; oferecer ordem decrescente e crescente e desempate estável. Exibir o período coberto por cada métrica; filtros de período podem vir depois.

## Definição das métricas

| Métrica | O que entra |
| --- | --- |
| **Gasto real líquido** | Total em BRL de compras reais aprovadas menos estornos e devoluções já registrados. Exibir bruto aprovado e devoluções na ficha. Não descontar taxas de processamento desse indicador: é gasto do comprador, não receita líquida do bot. |
| **Pagante** | Gasto real líquido maior que zero. Um usuário totalmente reembolsado volta a **Não pagantes**, mas conserva o histórico de compras. Fake, sandbox, pendências, gratuidades e cortesias não contam como gasto. |
| **Mensagens recebidas** | Eventos únicos de entrada do usuário em chat privado, incluindo texto, vídeo e comandos, independentemente de virarem figurinhas. Não contar saídas do bot, grupos, eventos internos ou reentregas. Contar a partir da instrumentação e mostrar a data inicial, sem guardar o conteúdo para calcular o total. |
| **Figurinhas entregues** | Jobs registrados como entregues pelo transporte. Mostrar falhas e entregas incertas separadamente na ficha, se disponíveis; não contar tentativas ou conversões sem entrega confirmada nesse total. |

A base já guarda usuários, jobs, pedidos e eventos de crédito. Reaproveitar registros confiáveis; não presumir que a tabela de deduplicação cobre todas as mensagens históricas ou que todo estorno já foi conciliado. Informar que os valores refletem os registros locais e marcar a cobertura quando incompleta. Levantar índices e medir tempo de consulta antes de aplicar agregações pesadas à lista.

## Ajuste manual de saldo

1. Na ficha, escolher **Adicionar** ou **Remover**, informar quantidade inteira e motivo obrigatório. Uma ação **Definir saldo disponível** pode calcular a diferença e usar o mesmo fluxo; não sobrescrever o saldo.
2. Mostrar prévia com o usuário selecionado, saldo disponível atual, valor do ajuste e saldo resultante. Se o saldo mudar entre prévia e confirmação, pedir nova confirmação, sem aplicar um valor calculado sobre saldo desatualizado.
3. Confirmar e gravar, na mesma transação, o evento de crédito imutável e a auditoria: identificador da operação, usuário, data, motivo, variação e saldo antes/depois. Repetir uma solicitação após duplo clique, timeout ou reenvio não deve aplicar o ajuste de novo. Uma correção posterior gera outro evento, não apaga o anterior.
4. Só remover **cortesias disponíveis**, nunca créditos comprados, grátis ou já reservados. Um ajuste manual não pode tornar o disponível negativo. Para figurinha, reservar na ordem grátis → cortesia → comprado; em caso de falha, a liberação volta à origem da reserva. Não reiniciar a cota, criar pedido fictício, emitir cobrança ou registrar receita. Limite inicial: 1.000 créditos por ajuste.
5. Não notificar o usuário automaticamente no MVP; a alteração fica visível na consulta de saldo do bot. A tela não reembolsa pagamentos. Operações financeiras continuam no fluxo próprio.

## Acesso e proteção dos dados

- Manter painel e rotas administrativas privados e exclusivos do dono. Não criar sistema multioperador. Antes de habilitar escritas, verificar que o acesso de rede está efetivamente restrito ao dono; se isso não puder ser garantido, entregar o catálogo somente leitura até fechar o controle de acesso. Registrar a origem como **painel do dono**; sem autenticação individual no app, não alegar que o log prova qual pessoa fez a operação.
- Alterações exigem requisição de escrita, validação do lado do servidor e as proteções de origem e CSRF do painel. Evitar expor telefone, identificador ou motivo em logs. Não exportar a base de usuários no MVP; definir retenção para perfil, auditoria e contadores sem apagar registros financeiros exigidos.

## Entregas e critérios de aceite

1. **Catálogo somente leitura:** lista, ficha, busca, paginação, filtros, ordenação e métricas com cobertura clara. Um número novo que envia `oi` aparece na lista como **Não pagante**, com zero figurinhas e uma mensagem recebida; reentregar o mesmo evento não duplica cadastro nem contagem. Grupo, status e mensagem própria não criam cadastro. Usuários sem número, nome ou foto continuam utilizáveis. Pagamento pendente, fake e cortesia não mudam o filtro; estorno registrado reduz o gasto líquido.
2. **Ajustes de crédito:** adicionar e remover pelo painel com motivo, prévia, confirmação e histórico. Testar dois envios iguais, saldo alterado por job concorrente e remoção maior que o disponível. Não alterar compras, reservas ativas ou métricas de receita. Validar em produção com um ajuste autorizado de teste e sua reversão auditada.
3. **Foto opcional:** verificar disponibilidade conforme privacidade do perfil, fallback por iniciais e impacto de consultas na latência. Usuário sem foto ou com acesso revogado não bloqueia a lista.

## Decisões para fechar antes de implementar

- Por quanto tempo manter dados de perfil e auditoria? Não assumir retenção indefinida. A remoção de créditos comprados ou grátis não faz parte deste fluxo; devoluções financeiras continuam separadas.
