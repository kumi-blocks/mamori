# Mamori

Binário do Mamori (守り, proteção), o controle de transações da plataforma Kumi. Antes de o dinheiro se mover, o seu sistema pergunta se a transação pode seguir. As suas regras e limites respondem `allow`, `deny` ou `review`, e o limite fica reservado até você dizer o que aconteceu.

O Mamori é um produto por si só: funciona com qualquer ledger ou gateway. Ele não move dinheiro e não lê saldo.

| `RUN_MODE` | O que roda |
|---|---|
| `api` | as rotas de `/mamori/v1` |
| `worker` | `MAMORI_WORKERS=relay,expiry,cleanup,simulation`: publica os eventos, devolve as reservas vencidas, apaga o que passou do prazo e roda as simulações |
| `all` | os dois no mesmo processo |

## Como funciona

1. Uma pessoa escreve uma **política**, com regras em [CEL](https://cel.dev) e limites, e a publica. Uma versão publicada não muda. Reverter publica de novo o conteúdo de uma versão anterior.
2. Ela liga a política a um **contexto**, o nome de um fluxo seu (`pix-out`, por exemplo), em um destes modos:

   | Modo | Efeito |
   |---|---|
   | `enforce` | Bloqueia |
   | `advisory` | Responde sempre `allow`. `verdict` mostra o que a política faria, e os limites contam |
   | `off` | Não avalia nem conta nada |

3. O seu app chama `POST /mamori/v1/decisions` com `Idempotency-Key` antes de cada transação e obedece a um campo só, `outcome`.
4. Depois de um `allow`, ele confirma (`/confirm`) ou libera (`/release`). Sem nenhum dos dois, a reserva volta ao limite em 15 minutos, ou no prazo que o pedido escolheu.

Um `review` espera uma pessoa, que aprova ou recusa com um motivo. O prazo é de cada política, 24 horas por padrão. O app sabe da resposta pelo evento `mamori.review.v1` ou perguntando o resultado da decisão, e só segue quando o `outcome` for `allow`.

Antes de publicar, uma simulação passa o rascunho pelas decisões já registradas e mostra quantas mudariam, de quanto e por qual regra.

Os limites são por valor ou por quantidade; por transação, dia, semana ou mês; no fuso que você escolher, com janela de horário opcional; para cada conta, grupo ou para o contexto inteiro. Duas decisões simultâneas não passam juntas de um teto.

As regras completas de comportamento estão em [docs/domain-rules.md](docs/domain-rules.md).

## API

| Rota | Escopo |
|---|---|
| `POST /policies`, `PUT /policies/{policy_id}/draft` | `mamori:policies:write` |
| `GET /policies`, `/policies/{policy_id}`, `/policies/{policy_id}/versions`, `/policies/{policy_id}/versions/{version}` e `GET /contexts` | `mamori:policies:read` |
| `POST /policies/{policy_id}/publish`, `/policies/{policy_id}/revert` e `PUT /contexts/{context}` | `mamori:policies:publish` |
| `POST /decisions`, `/decisions/{decision_id}/confirm`, `/decisions/{decision_id}/release`, `GET /decisions/{decision_id}/outcome` e `POST /evaluations` | `mamori:decisions:write` |
| `GET /decisions`, `/decisions/{decision_id}` e `GET /reviews` | `mamori:decisions:read` |
| `POST /simulations` | `mamori:policies:write` |
| `GET /simulations` e `/simulations/{simulation_id}` | `mamori:decisions:read` |
| `POST /reviews/{decision_id}/approve` e `/reviews/{decision_id}/refuse` | `mamori:reviews:write` |

Todas ficam em `/mamori/v1`. Quem pode chamar cada uma está em `api/openapi/mamori.v1.access.csv`, e o contrato, em `api/openapi/mamori.v1.yaml`. O Swagger UI fica em `/mamori/v1/docs` (`API_DOCS_MODE`: `protected` exige token, `public`, `off`).

O contrato sai do código: `make openapi` regrava os dois arquivos.

## Eventos

| Tópico | Quando |
|---|---|
| `mamori.decision.v1` | Uma decisão saiu `deny` ou `review` |
| `mamori.review.v1` | Uma revisão foi aprovada, recusada ou venceu |
| `mamori.policy.v1` | Uma versão foi publicada, por publicação ou reversão |
| `mamori.audit.v1` | Publicação, reversão, mudança de contexto, recusa e resposta de uma revisão, para a trilha de auditoria |

Nenhum evento leva contas, metadados ou quem iniciou a transação.

## Configuração

| Variável | Padrão | Para quê |
|---|---|---|
| `DATABASE_URL` | | Papel da API no Postgres. Não pode ser superusuário, `BYPASSRLS` nem dono das tabelas |
| `MAMORI_JOBS_DATABASE_URL` | | Papel dos workers, diferente do da API |
| `DATABASE_SCHEMA` | `mamori` | Base do schema, `<base>_mamori` |
| `MAMORI_WORKERS` | `relay,expiry,cleanup,simulation` | Workers que este processo roda |
| `MAMORI_REQUEST_RETENTION` | `2160h` | Por quanto tempo o pedido completo de uma decisão e as reservas dela são guardados |
| `MAMORI_DECISION_TIMEOUT` | `200ms` | Tempo máximo de uma decisão, confirmação, liberação ou resposta de revisão no banco. Depois disso a resposta é `503`, e repetir o pedido é seguro |
| `MAMORI_EXPIRY_INTERVAL` | `5s` | Intervalo entre duas buscas por reservas vencidas |
| `MAMORI_EXPIRY_BATCH` | `500` | Máximo de decisões que um tenant vence por busca |
| `MAMORI_COMPILED_POLICIES` | `1000` | Versões de política compiladas que cada instância mantém |

O processo não sobe sem uma licença que tenha o produto `mamori`. Com a licença vencida ele sobe e decide, e só a criação de políticas é recusada.

## Rodar

O perfil `local` (`config/local.env`) roda na sua máquina contra a infra do ambiente de dev:

```bash
export KUMI_DEV_HOST=<host do ambiente de dev>
make run
```

`make run` emite a licença de desenvolvimento, cria e migra o banco `mamori_<usuário>` e sobe API e workers em `:8170`, com o admin em `:8171`. Ele precisa dos repositórios `tools` e `libs` clonados ao lado deste.

## Testar

| Comando | O que roda |
|---|---|
| `make test` | testes de unidade e do contrato |
| `make test-integration` | a API e os workers contra um Postgres e um Redpanda do Testcontainers |
| `make test-load` | a decisão sob carga: transações por segundo e latência, com e sem disputa por um contador |
| `make lint` | gofmt, `go vet`, golangci-lint, Squawk nas migrações e vacuum no contrato |

### Carga

`make test-load` decide e confirma num Postgres com `fsync` ligado, com 32 chamadores em laço (o teto) e depois a 50% e 80% desse teto. `make test-load LOAD_NETWORK=1ms` roda só com 1 ms de ida e volta de rede até o banco; `0s`, só sem ela.

**Medição de 2026-12-24**, no `e1c16b1` (container de nuvem compartilhado, 4 CPUs, pool de 10, 1 ms de rede). Mediana de 6 execuções, cada uma com 3 rodadas de 5 s, e taxas fixas perto de metade do teto:

| Limite | Carga | Transações/s | Decidir p50 (ms) | Decidir p95 (ms) | Decidir p99 (ms) |
|---|---|---|---|---|---|
| por conta | teto | 444 | 35,3 | 41,6 | 45,1 |
| por conta | 240/s | 239 | 11,1 | 13,7 | 14,9 |
| do contexto inteiro | teto | 184 | 85,1 | 150,7 | 198,7 |
| do contexto inteiro | 100/s | 100 | 11,6 | 14,6 | 15,9 |

A mesma versão variou até 14% no teto entre execuções. Para comparar duas versões, alterne-as na mesma máquina, com pelo menos 5 execuções de cada e nada mais rodando.

Antes de todo push na `develop` que mude mais que Markdown, rode `make pre-push` com o Docker de pé, já com o `git pull --rebase` feito. Se a `develop` andar durante a rodada, faça o rebase e repita só quando os commits novos mexerem no código que a sua mudança usa ou altera. Ele roda o mesmo que o CI e mais as suítes que precisam de Docker (`make test-integration`). Essas o CI não roda, para poupar os minutos do Actions: o `integration.yml` só sobe à mão (`workflow_dispatch`). O `pre-push` também falha quando o código alcança uma vulnerabilidade publicada (`make vuln`, com o govulncheck) ou quando um commit novo traz um segredo (`make secrets`, com o gitleaks).

O `make contract-gate`, que o `pre-push` roda, compara o contrato com o da `develop` remota e recusa a quebra sem motivo. O motivo vai no fim da mensagem do commit que quebra: `Api-Breaking: <motivo>`.
