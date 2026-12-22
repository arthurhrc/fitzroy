# FitzRoy

Ensaia uma migração de PostgreSQL em uma cópia e mostra as linhas que ela estragou, antes de ela chegar à produção.

Você entrega um `pg_dump` e a migração. O FitzRoy restaura a cópia em um PostgreSQL temporário, tira um retrato, roda a migração e compara linha por linha, pela chave primária. O que você declarou como esperado passa. O resto reprova.

```
$ fitzroy exemplos/centavos/ingenua.json
Centavos com ponto flutuante
ingenua.sql sobre copia.sql, PostgreSQL 17.5, em 1,7 s

reprova 1
  pedidos: valor_centavos não é valor * 100 em 3 linhas
    id = 2: esperado 1999, obtido 1998
    id = 3: esperado 29, obtido 28
    id = 5: esperado 435, obtido 434

confere
  pedidos: a coluna valor sumiu, como declarado

travas que bloqueiam
  pedidos: leitura e escrita por 2 ms (linha 3: ALTER TABLE pedidos ADD COLUMN valor_centavos bigint)
```

São 3 linhas erradas em 200.000, cada uma por um centavo. O mesmo resultado sai em `fitzroy.html`, com a contagem de cada tabela, todas as travas e o tempo de cada comando.

## Por que FitzRoy

Robert FitzRoy (1805-1865) foi o oficial da marinha britânica que comandou o HMS Beagle na viagem de Darwin. Em 1854, assumiu o serviço de meteorologia que deu origem ao Met Office. Depois que uma tempestade afundou o navio Royal Charter, em 1859, ele organizou um sistema de avisos: a partir de 1861, cones e tambores içados em mastros diziam aos portos que vinha vendaval. Às suas previsões ele deu o nome de *forecasts*.

A ferramenta faz o mesmo por uma migração: avisa da tempestade antes de o navio sair do porto. A decisão de zarpar continua sendo sua.

## Experimente

Precisa de Go 1.26 ou mais novo. Não precisa ter PostgreSQL nem Docker: na primeira vez, o servidor temporário é baixado.

```sh
git clone https://github.com/arthurhrc/fitzroy
cd fitzroy
go run . exemplos/centavos/ingenua.json
```

A pasta `exemplos/centavos` converte a mesma tabela de reais para centavos de três jeitos:

| Versão | O que acontece |
|---|---|
| `ingenua` | passa por ponto flutuante, onde 19.99 * 100 é 1998.9999999999998, e perde um centavo |
| `correta` | faz a conta em `numeric` e passa |
| `travada` | faz a conta certa dentro de uma transação só, e ninguém lê a tabela até o fim do `UPDATE` |

## Ensaiar a sua migração

```json
{
  "nome": "Pedidos em centavos",
  "copia": "copia.sql",
  "migracao": "0042_centavos.sql",
  "postgres": 17,
  "trava_maxima": "500ms",
  "espera": {
    "pedidos": {
      "mudam": ["valor_centavos = valor * 100"],
      "colunas_somem": ["valor"],
      "linhas_somem": "situacao = 'rascunho'"
    }
  }
}
```

- `copia`: um arquivo do `pg_dump`, ou o endereço de um banco descartável. Com `"$COPIA_URL"`, o endereço vem da variável de ambiente. Dumps que não são texto precisam do `pg_restore` instalado.
- `migracao` ou `comando`: um arquivo SQL, ou o comando da sua ferramenta, como `["yarn", "prisma", "migrate", "deploy"]`. O comando recebe a cópia em `DATABASE_URL` e nas variáveis `PG*`; se ele lê outras, liste em `variaveis`.
- `transacao_unica`: `true` se a sua ferramenta aplica o arquivo inteiro em uma transação, como o Prisma. Sem isso, cada comando é gravado assim que termina, como no `psql`, e as travas parecem mais curtas do que serão.
- `trava_maxima`: por quanto tempo uma tabela pode ficar sem leitura ou escrita. O padrão é 1 s.
- `mudam`: à esquerda, a coluna depois da migração; à direita, uma expressão SQL sobre a linha de antes. Nomes com maiúsculas vão entre aspas: `"\"valorCentavos\" = valor * 100"`. Se a coluna antiga era de ponto flutuante, pode haver fração de centavo guardada; a regra exata acusa essas linhas, e `round(valor::numeric * 100)` declara que arredondar é o esperado.
- `linhas_somem`, `linhas_aparecem`: a condição SQL das linhas que podem sumir (vista antes) ou surgir (vista depois).
- `tabela_some`: `true` se a tabela deve deixar de existir.

O código de saída é 0 se nada fugiu do declarado, 1 se algo fugiu e 2 se o ensaio não aconteceu, então dá para usar em CI.

O terminal e o relatório mostram valores reais da cópia. Com `-sem-valores`, saem só nomes, contagens, travas e tempos, e a saída do comando é omitida. Use em CI quando a cópia tiver dados pessoais. Os nomes e as expressões que você escreveu no ensaio continuam aparecendo.

## O que reprova

| Reprova | Só vira nota |
|---|---|
| linha que mudou, sumiu ou surgiu sem declaração | tabela ou coluna renomeada |
| regra que não confere | tipo que mudou sem mudar nenhum valor |
| coluna ou tabela que sumiu com valores | coluna nova sem regra |
| trava que bloqueia além do limite | tabela reescrita inteira |
| migração que falha ou não faz `COMMIT` | |

## Em que banco ela escreve

A migração roda de verdade, então o destino precisa poder ser perdido:

- Com um arquivo, o destino é sempre o servidor temporário, em uma porta livre de `127.0.0.1`. Ele é apagado no fim.
- Com um endereço, o FitzRoy recusa o banco que não tiver esta marca, ou que tiver outra conexão aberta. Ele nunca cria a marca por você.

  ```sql
  COMMENT ON DATABASE copia_de_ensaio IS 'descartavel';
  ```

- Com `comando`, todo endereço de PostgreSQL herdado do ambiente é trocado pelo da cópia. Se o comando termina sem gravar nada nela, o ensaio dá erro.

Senhas de conexão saem como `***`, inclusive na saída do comando.

## Limites

- A troca de endereços não alcança o que o comando lê sozinho, como um `.env` com outro nome de variável, nem um `DB_HOST` separado. Rode onde a senha de produção não existe.
- Os tempos são desta máquina, sem tráfego e, no servidor temporário, sem `fsync`. Servem para comparar e achar o que bloqueia, não para prever a duração. Em produção, uma trava ainda espera as consultas em andamento e enfileira as seguintes.
- Em um arquivo SQL, as travas são lidas antes de cada `COMMIT`. Em `comando`, `DO`, `CALL` e `CREATE INDEX CONCURRENTLY`, são observadas de fora a cada 5 ms, e uma mais curta pode escapar.
- São comparados tabelas, colunas e linhas. Índices, restrições, sequências, visões, funções e permissões não.
- A cópia precisa ser um `pg_dump` ou SQL comum. Um backup em JSON ou CSV tem de virar SQL antes.
- Sem chave primária, a comparação é por conteúdo: uma linha alterada aparece como uma que sumiu e outra que surgiu, e regras não se aplicam.
- O retrato ocupa mais uma vez o tamanho dos dados e fica no esquema `fitzroy` da cópia durante o ensaio. Foi usado com centenas de milhares de linhas, não com bilhões.
- O servidor temporário vai do PostgreSQL 13 ao 18, usa ordenação `C`, não roda como root e só tem as extensões que acompanham o PostgreSQL, quando o pacote as traz. Para PostGIS e outras, use o endereço de um banco com elas.

## Parecidos

[migration-rehearsal](https://github.com/Bishu00102/migration-rehearsal) também ensaia em uma cópia e vai mais longe em volta dos dados: `down`, tráfego simulado, mascaramento e MySQL. Ele compara cada tabela por uma impressão digital, depois do `down`; não diz qual linha ficou errada nem confere uma regra. [migrate-safe](https://github.com/ahmed-hashim-pro/migrate-safe) mede travas sob tráfego, e [Squawk](https://github.com/sbdchd/squawk) acha SQL arriscado sem precisar de cópia. Combinam bem com o FitzRoy.

MIT
