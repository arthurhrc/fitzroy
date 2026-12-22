package ensaio

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/arthurhrc/antessala/internal/apoio"
	"github.com/arthurhrc/antessala/internal/banco"
)

// O próprio binário de teste faz o papel do comando de migração.
func TestMain(m *testing.M) {
	if sql := os.Getenv("ANTESSALA_TESTE_SQL"); sql != "" {
		if err := comandoFalso(sql); err != nil {
			fmt.Println(err)
			os.Exit(3)
		}
		return
	}
	apoio.Rodar(m)
}

func comandoFalso(sql string) error {
	ctx := context.Background()
	fmt.Println("migrando", os.Getenv("DATABASE_URL"))
	c, err := pgx.Connect(ctx, os.Getenv(os.Getenv("ANTESSALA_TESTE_VARIAVEL")))
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	return c.PgConn().Exec(ctx, sql).Close()
}

func plano(t *testing.T, bd, migracao string, e map[string]Espera) *Plano {
	t.Helper()
	arquivo := filepath.Join(t.TempDir(), "migracao.sql")
	if err := os.WriteFile(arquivo, []byte(migracao), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &Plano{Nome: "teste", Copia: bd, Migracao: arquivo, TravaMaxima: "1m", Espera: e}
	if err := p.preparar(); err != nil {
		t.Fatal(err)
	}
	return p
}

func ensaiar(t *testing.T, p *Plano) *Laudo {
	t.Helper()
	l, err := Ensaiar(t.Context(), p, Opcoes{Amostra: 10, Andamento: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func textos(l *Laudo) (s []string) {
	for _, p := range l.Problemas {
		x := p.Texto
		if p.Tabela != "" {
			x = p.Tabela + ": " + x
		}
		for _, e := range p.Exemplos {
			x += fmt.Sprintf(" [%s|%s|%s]", e.Chave, e.De, e.Para)
		}
		s = append(s, x)
	}
	return
}

const loja = `create type situacao as enum ('aberto', 'pago');
	create table pedido (id int primary key, valor numeric(10,3), quando timestamptz, situacao situacao, obs text, dados json);
	insert into pedido values
		(1, 10, '2026-01-01 00:00+00', 'aberto', null, '{"a": 1}'),
		(2, 1.235, '2026-01-02 15:30+00', 'pago', null, null),
		(3, null, null, null, null, null);
	create table "Item Solto" ("Nome" text, preco float8);
	insert into "Item Solto" values ('a', 0.1), ('a', 0.1), ('b', 0.2);
	create table linha (pedido int references pedido on delete cascade, n int, qtd int, primary key (pedido, n));
	insert into linha values (1, 1, 5), (1, 2, 6), (2, 1, 7);`

func TestMigracoes(t *testing.T) {
	for _, caso := range []struct {
		nome, sql string
		espera    map[string]Espera
		quero     []string
	}{
		{"nada muda", "create index on pedido (valor)", nil, nil},
		{"linha alterada", "update pedido set valor = 11 where id = 1", nil,
			[]string{"pedido: valor mudou em 1 linha [id = 1|10.000|11.000]"}},
		{"nulo preenchido", "update pedido set valor = 0 where id = 3", nil,
			[]string{"pedido: valor mudou em 1 linha [id = 3|NULL|0.000]"}},
		{"chave composta", "update linha set qtd = 0 where pedido = 1 and n = 2", nil,
			[]string{"linha: qtd mudou em 1 linha [pedido = 1, n = 2|6|0]"}},
		{"cascata esquecida", "delete from pedido where id = 1",
			map[string]Espera{"pedido": {LinhasSomem: "situacao = 'aberto'"}},
			[]string{"linha: sumiram 2 linhas [pedido = 1, n = 1|(1,1,5)|] [pedido = 1, n = 2|(1,2,6)|]"}},
		{"linha que devia sumir", "select 1; create table x()",
			map[string]Espera{"linha": {LinhasSomem: "qtd = 7"}},
			[]string{"linha: 1 linha devia sumir e continua lá [pedido = 2, n = 1|(2,1,7)|]"}},
		{"linha nova", "insert into linha values (3, 1, 1), (3, 2, 2)",
			map[string]Espera{"linha": {LinhasAparecem: "qtd = 1"}},
			[]string{"linha: surgiu 1 linha [pedido = 3, n = 2|(3,2,2)|]"}},
		{"precisão perdida", "alter table pedido alter valor type numeric(10,2)", nil,
			[]string{"pedido: valor passou de numeric(10,3) para numeric(10,2) e o valor mudou em 1 linha [id = 2|1.235|1.24]"}},
		{"hora perdida", "set timezone = 'UTC'; alter table pedido alter quando type date", nil,
			[]string{"pedido: quando passou de timestamp with time zone para date e o valor mudou em 1 linha [id = 2|2026-01-02 15:30:00+00|2026-01-02 00:00:00+00]"}},
		{"tipo maior", "alter table pedido alter id type bigint, alter valor type numeric(20,6)", nil, nil},
		{"tipo do usuário removido", "alter table pedido alter situacao type text; drop type situacao", nil, nil},
		{"regra no lugar", "alter table pedido alter valor type bigint using round(valor * 1000)",
			map[string]Espera{"pedido": {Mudam: []string{"valor = valor * 1000"}}}, nil},
		{"regra com renome", "alter table pedido rename valor to milesimos; alter table pedido alter milesimos type bigint using milesimos * 1000; update pedido set milesimos = 1 where id = 2",
			map[string]Espera{"pedido": {Mudam: []string{"milesimos = valor * 1000"}}},
			[]string{"pedido: milesimos não é valor * 1000 em 1 linha [id = 2|1235|1]"}},
		{"coluna da regra faltou", "create table x()",
			map[string]Espera{"pedido": {Mudam: []string{"centavos = valor * 100"}, ColunasSomem: []string{"valor"}}},
			[]string{"pedido: a coluna valor devia sumir e continua lá", `pedido: a coluna centavos, da regra "centavos = valor * 100", não existe depois da migração`}},
		{"coluna com valor sumiu", "alter table pedido drop valor, drop obs", nil,
			[]string{"pedido: a coluna valor sumiu com 2 valores"}},
		{"renomes", "alter table pedido rename valor to preco; alter table pedido rename to venda", nil, nil},
		{"nomes trocados", "alter table linha rename n to x; alter table linha rename qtd to n; alter table linha rename x to qtd", nil, nil},
		{"tabela recriada", "create table nova (n int, pedido int, qtd int, primary key (pedido, n)); insert into nova select n, pedido, qtd from linha where qtd > 5; drop table linha; alter table nova rename to linha", nil,
			[]string{"linha: sumiu 1 linha [pedido = 1, n = 1|(1,1,5)|]"}},
		{"tabela sumiu", "drop table linha", nil, []string{"linha: a tabela sumiu com 3 linhas"}},
		{"tabela sumiu como declarado", "drop table linha", map[string]Espera{"linha": {TabelaSome: true}}, nil},
		{"sem chave", `delete from "Item Solto" where ctid = (select min(ctid) from "Item Solto"); update "Item Solto" set preco = 0.3 where "Nome" = 'b'`, nil,
			[]string{"Item Solto: sumiram 2 linhas [|(a,0.1)|] [|(b,0.2)|]", "Item Solto: surgiu 1 linha [|(b,0.3)|]"}},
		{"chave repetida", "alter table linha drop constraint linha_pkey; insert into linha values (1, 1, 5)", nil,
			[]string{"linha: surgiu 1 linha [pedido = 1, n = 1|(1,1,5)|]"}},
		{"json reescrito", `update pedido set dados = '{"a":2}' where id = 1`, nil,
			[]string{`pedido: dados mudou em 1 linha [id = 1|{"a": 1}|{"a":2}]`}},
		{"esvaziada", "truncate linha", nil,
			[]string{"linha: sumiram 3 linhas [pedido = 1, n = 1|(1,1,5)|] [pedido = 1, n = 2|(1,2,6)|] [pedido = 2, n = 1|(2,1,7)|]"}},
		{"RLS não esconde", "alter table linha enable row level security; alter table linha force row level security; delete from linha where qtd = 7", nil,
			[]string{"linha: sumiu 1 linha [pedido = 2, n = 1|(2,1,7)|]"}},
		{"falha", "create table y();\n\ninsert into pedido values (1)", nil,
			[]string{`a migração falhou na linha 3: duplicate key value violates unique constraint "pedido_pkey" (Key (id)=(1) already exists.)`}},
		{"transação aberta", "begin; delete from linha", nil,
			[]string{"o arquivo termina com uma transação aberta; sem COMMIT, nada depois do BEGIN é gravado"}},
		{"fora de transação", "create index concurrently i on pedido (valor); do $$ begin update linha set qtd = 0 where qtd = 7; commit; end $$; discard all; vacuum pedido", nil,
			[]string{"linha: qtd mudou em 1 linha [pedido = 2, n = 1|7|0]"}},
	} {
		t.Run(caso.nome, func(t *testing.T) {
			bd := apoio.Banco(t, true, loja)
			l := ensaiar(t, plano(t, bd, caso.sql, caso.espera))
			if tem := textos(l); !slices.Equal(tem, caso.quero) {
				t.Errorf("quero:\n  %s\nveio:\n  %s", strings.Join(caso.quero, "\n  "), strings.Join(tem, "\n  "))
			}
			if s := apoio.Valor(t, bd, "select count(*)::text from pg_namespace where nspname = 'antessala'"); s != "0" {
				t.Error("o retrato ficou no banco")
			}
		})
	}
}

func TestParticionadaEHeranca(t *testing.T) {
	bd := apoio.Banco(t, true, `create table medida (dia date, v int, primary key (dia)) partition by range (dia);
		create table medida_1 partition of medida for values from ('2026-01-01') to ('2026-02-01');
		create table medida_2 partition of medida for values from ('2026-02-01') to ('2026-03-01');
		insert into medida values ('2026-01-05', 1), ('2026-02-05', 2);
		create table base (id int primary key); insert into base values (1);
		create table filha () inherits (base); insert into filha values (2);`)
	l := ensaiar(t, plano(t, bd, "update medida set v = 9 where v = 2; delete from filha", nil))
	quero := []string{"filha: sumiu 1 linha [|(2)|]", "medida: v mudou em 1 linha [dia = 2026-02-05|2|9]"}
	if tem := textos(l); !slices.Equal(tem, quero) {
		t.Fatal(tem)
	}
}

func trava(l *Laudo, tabela, modo string) *Trava {
	for i, t := range l.Travas {
		if t.Tabela == tabela && t.Modo == modo {
			return &l.Travas[i]
		}
	}
	return nil
}

func TestTravas(t *testing.T) {
	bd := apoio.Banco(t, true, loja)
	p := plano(t, bd, `alter table pedido add x int;
		create index on linha (qtd);
		begin; alter table "Item Solto" add y int; select pg_sleep(0.3); commit;
		update pedido set x = 1;`, nil)
	p.limite = 250 * time.Millisecond
	l := ensaiar(t, p)
	if tr := trava(l, "pedido", "AccessExclusiveLock"); tr == nil || tr.Bloqueia() != "leitura e escrita" || !strings.HasPrefix(tr.Onde, "linha 1:") {
		t.Errorf("a trava curta do ALTER escapou: %+v", l.Travas)
	}
	if tr := trava(l, "linha", "ShareLock"); tr == nil || tr.Bloqueia() != "escrita" {
		t.Errorf("a trava do índice escapou: %+v", l.Travas)
	}
	if tr := trava(l, "pedido", "RowExclusiveLock"); tr == nil || tr.Bloqueia() != "" {
		t.Errorf("a trava do UPDATE escapou: %+v", l.Travas)
	}
	// As outras travas podem passar do limite em uma máquina ocupada.
	if !slices.ContainsFunc(textos(l), func(s string) bool {
		return strings.HasPrefix(s, "Item Solto: leitura e escrita bloqueada por ") && strings.Contains(s, "acima do limite de 250 ms (linha 3:")
	}) {
		t.Errorf("a trava longa não reprovou: %v", textos(l))
	}
}

func TestTransacaoUnicaSeguraATravaAteOFim(t *testing.T) {
	bd := apoio.Banco(t, true, loja)
	const sql = "alter table pedido add x int; select pg_sleep(0.3)"
	l := ensaiar(t, plano(t, bd, sql, nil))
	if tr := trava(l, "pedido", "AccessExclusiveLock"); tr == nil || strings.Contains(tr.Onde, "sleep") {
		t.Errorf("%+v", l.Travas)
	}
	p := plano(t, bd, "alter table pedido drop x; select pg_sleep(0.3)", nil)
	p.TransacaoUnica = true
	l = ensaiar(t, p)
	if tr := trava(l, "pedido", "AccessExclusiveLock"); tr == nil || tr.Duracao < 300*time.Millisecond {
		t.Errorf("a trava devia durar até o COMMIT: %+v", l.Travas)
	}
	p = plano(t, bd, "delete from linha; create index concurrently on pedido (valor)", nil)
	p.TransacaoUnica = true
	if tem := textos(ensaiar(t, p)); len(tem) != 1 || !strings.Contains(tem[0], "cannot run inside a transaction block") {
		t.Error(tem)
	}
	if n := apoio.Valor(t, bd, "select count(*)::text from linha"); n != "3" {
		t.Error("a falha não desfez o arquivo inteiro")
	}
}

func TestTravaRepetidaReprovaUmaVez(t *testing.T) {
	bd := apoio.Banco(t, true, loja)
	// Trocar o tipo refaz o índice, que pede outra trava na mesma tabela.
	p := plano(t, bd, "alter table linha alter n type bigint", nil)
	p.limite = time.Nanosecond
	l := ensaiar(t, p)
	if trava(l, "linha", "ShareLock") == nil {
		t.Fatalf("o caso não repete a trava: %+v", l.Travas)
	}
	n := 0
	for _, s := range textos(l) {
		if strings.HasPrefix(s, "linha: ") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a mesma trava reprovou %d vezes: %v", n, textos(l))
	}
}

func TestSemValores(t *testing.T) {
	const pessoas = "create table pessoa (id text primary key, email text unique); insert into pessoa values ('segredo1', 'segredo2'), ('x', 'y')"
	for nome, sql := range map[string]string{
		"linhas":    "update pessoa set email = 'segredo3' where id = 'segredo1'; delete from pessoa where id = 'x'; insert into pessoa values ('segredo4', '')",
		"falha":     "update pessoa set email = 'segredo2'",
		"conversão": "alter table pessoa alter email type int using email::int",
	} {
		t.Run(nome, func(t *testing.T) {
			bd := apoio.Banco(t, true, pessoas)
			l, err := Ensaiar(t.Context(), plano(t, bd, sql, nil), Opcoes{Amostra: 10, SemValores: true, Andamento: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			if len(l.Problemas) == 0 {
				t.Error("não reprovou")
			}
			if s := fmt.Sprintf("%+v", l); strings.Contains(s, "segredo") {
				t.Errorf("vazou: %s", s)
			}
		})
	}
	t.Run("comando", func(t *testing.T) {
		bd := apoio.Banco(t, true, pessoas)
		var saida strings.Builder
		p := planoComComando(t, bd, "DATABASE_URL", "begin; delete from pessoa where id = 'segredo1'; select pg_sleep(0.1); commit")
		l, err := Ensaiar(t.Context(), p, Opcoes{Amostra: 10, SemValores: true, Andamento: &saida})
		if err != nil {
			t.Fatal(err)
		}
		if s := fmt.Sprintf("%+v", l) + saida.String(); strings.Contains(s, "segredo") || strings.Contains(s, "migrando") {
			t.Errorf("vazou: %s", s)
		}
	})
	t.Run("restauração", func(t *testing.T) {
		copia := filepath.Join(t.TempDir(), "copia.sql")
		if err := os.WriteFile(copia, []byte("create table t (id int);\ncopy t from stdin;\nsegredo\n\\.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		p := plano(t, "postgres://x/y", "select 1", nil)
		p.Copia = copia
		_, err := Ensaiar(t.Context(), p, Opcoes{SemValores: true, Andamento: io.Discard})
		if err == nil || strings.Contains(err.Error(), "segredo") || !strings.Contains(err.Error(), "22P02") {
			t.Error(err)
		}
	})
}

func planoComComando(t *testing.T, bd, variavel, sql string) *Plano {
	t.Helper()
	t.Setenv("ANTESSALA_TESTE_SQL", sql)
	t.Setenv("ANTESSALA_TESTE_VARIAVEL", variavel)
	p := &Plano{Nome: "teste", Copia: bd, Comando: []string{os.Args[0]}, TravaMaxima: "1m"}
	if err := p.preparar(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestComandoSoEnxergaACopia(t *testing.T) {
	producao := apoio.Banco(t, false, loja)
	bd := apoio.Banco(t, true, loja)

	t.Setenv("DIRECT_URL", producao)
	p := planoComComando(t, bd, "DIRECT_URL", "begin; lock table linha in access exclusive mode; delete from linha; select pg_sleep(0.3); commit")
	var saida strings.Builder
	l, err := Ensaiar(t.Context(), p, Opcoes{Amostra: 1, Andamento: &saida})
	if err != nil {
		t.Fatal(err, saida.String())
	}
	if tem := textos(l); len(tem) != 1 || !strings.HasPrefix(tem[0], "linha: sumiram 3 linhas") {
		t.Error(tem)
	}
	if tr := trava(l, "linha", "AccessExclusiveLock"); tr == nil || tr.Duracao < 100*time.Millisecond {
		t.Errorf("a trava do comando escapou: %+v", l.Travas)
	}
	if n := apoio.Valor(t, producao, "select count(*)::text from linha"); n != "3" {
		t.Errorf("o banco de origem ficou com %s linhas", n)
	}
	if s := saida.String(); !strings.Contains(s, "migrando postgres://postgres:***@") {
		t.Errorf("saída sem máscara: %s", s)
	}
}

func TestComandoQueNaoTocaACopia(t *testing.T) {
	bd := apoio.Banco(t, true, loja)
	_, err := Ensaiar(t.Context(), planoComComando(t, bd, "DATABASE_URL", "select 1"), Opcoes{Amostra: 1, Andamento: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "sem gravar nada na cópia") {
		t.Fatal(err)
	}
}

func TestComandoQueFalha(t *testing.T) {
	bd := apoio.Banco(t, true, loja)
	l := ensaiar(t, planoComComando(t, bd, "DATABASE_URL", "select 1/0"))
	if tem := textos(l); !slices.Equal(tem, []string{"o comando da migração terminou com código 3"}) {
		t.Fatal(tem)
	}
}

func TestRecusaBancoNaoMarcadoSemTocarNele(t *testing.T) {
	bd := apoio.Banco(t, false, loja)
	antes := apoio.Valor(t, bd, "select txid_snapshot_xmax(txid_current_snapshot())::text")
	_, err := Ensaiar(t.Context(), plano(t, bd, "drop table linha", nil), Opcoes{Amostra: 1, Andamento: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "recusado") {
		t.Fatal(err)
	}
	if depois := apoio.Valor(t, bd, "select txid_snapshot_xmax(txid_current_snapshot())::text"); depois != antes {
		t.Errorf("houve escrita: transação %s virou %s", antes, depois)
	}
	if n := apoio.Valor(t, bd, "select count(*)::text from linha"); n != "3" {
		t.Error("a migração rodou")
	}
}

func TestEsperaErradaNaoRodaAMigracao(t *testing.T) {
	for nome, caso := range map[string]struct {
		e     map[string]Espera
		quero string
	}{
		"tabela":    {map[string]Espera{"pedidos": {}}, `"pedidos" não existe`},
		"coluna":    {map[string]Espera{"pedido": {ColunasSomem: []string{"valro"}}}, `"valro"`},
		"expressao": {map[string]Espera{"pedido": {Mudam: []string{"centavos = valro * 100"}}}, "valro"},
		"filtro":    {map[string]Espera{"pedido": {LinhasSomem: "situacao = "}}, "linhas_somem"},
		"chave":     {map[string]Espera{"Item Solto": {LinhasSomem: "true"}}, "chave primária"},
	} {
		t.Run(nome, func(t *testing.T) {
			bd := apoio.Banco(t, true, loja)
			_, err := Ensaiar(t.Context(), plano(t, bd, "drop table linha", caso.e), Opcoes{Amostra: 1, Andamento: io.Discard})
			if err == nil || !strings.Contains(err.Error(), caso.quero) {
				t.Fatal(err)
			}
			if n := apoio.Valor(t, bd, "select count(*)::text from linha"); n != "3" {
				t.Error("a migração rodou")
			}
		})
	}
}

func TestExemplos(t *testing.T) {
	for nome, confere := range map[string]func([]string) bool{
		"ingenua": func(s []string) bool {
			return slices.Equal(s, []string{"pedidos: valor_centavos não é valor * 100 em 3 linhas" +
				" [id = 2|1999|1998] [id = 3|29|28] [id = 5|435|434]"})
		},
		"correta": func(s []string) bool { return len(s) == 0 },
		"travada": func(s []string) bool {
			return len(s) == 1 && strings.HasPrefix(s[0], "pedidos: leitura e escrita bloqueada por")
		},
	} {
		t.Run(nome, func(t *testing.T) {
			p, err := Ler(filepath.Join("..", "..", "exemplos", "centavos", nome+".json"))
			if err != nil {
				t.Fatal(err)
			}
			bd := apoio.Banco(t, true, "")
			if _, err := banco.Restaurar(t.Context(), bd, p.Copia); err != nil {
				t.Fatal(err)
			}
			p.Copia = bd
			if nome != "travada" {
				p.limite = time.Minute // só o valor está em jogo
			}
			if tem := textos(ensaiar(t, p)); !confere(tem) {
				t.Error(tem)
			}
		})
	}
}

func TestAmbiente(t *testing.T) {
	const copia = "postgres://eu:senha@127.0.0.1:9/copia?sslmode=disable"
	amb, err := ambiente([]string{
		"PATH=/bin", "DATABASE_URL=postgres://prod/a", "OUTRO=postgresql+asyncpg://prod/a?x=1", "PGHOST=prod",
		"PGSERVICE=prod", "JDBC=jdbc:postgresql://prod/a", "DSN=host=prod dbname=a", "NET=Server=prod;Database=a",
	}, copia, []string{"SHADOW"})
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(amb, "\n"); strings.Contains(s, "prod") {
		t.Error(s)
	}
	for _, kv := range []string{"PATH=/bin", "DATABASE_URL=" + copia, "SHADOW=" + copia,
		"OUTRO=postgresql+asyncpg://eu:senha@127.0.0.1:9/copia?sslmode=disable", "PGHOST=127.0.0.1", "PGPORT=9"} {
		if !slices.Contains(amb, kv) {
			t.Errorf("faltou %s", kv)
		}
	}
}

func TestLerPlano(t *testing.T) {
	pasta := t.TempDir()
	ler := func(json string) (*Plano, error) {
		_ = os.WriteFile(filepath.Join(pasta, "m.sql"), nil, 0o600)
		caminho := filepath.Join(pasta, "p.json")
		_ = os.WriteFile(caminho, []byte(json), 0o600)
		return Ler(caminho)
	}
	t.Setenv("URL_DA_COPIA", "postgres://x/y")
	p, err := ler(`{"copia": "$URL_DA_COPIA", "migracao": "m.sql"}`)
	if err != nil || p.Copia != "postgres://x/y" || p.limite != time.Second || p.Migracao != filepath.Join(p.pasta, "m.sql") {
		t.Fatal(p, err)
	}
	for _, ruim := range []string{
		`{"migracao": "m.sql"}`, `{"copia": "c.sql"}`, `{"copia": "$NAO_EXISTE_NADA", "migracao": "m.sql"}`,
		`{"copia": "c.sql", "migracao": "m.sql", "comando": ["x"]}`, `{"copia": "c.sql", "migracao": "m.sql", "esperra": {}}`,
		`{"copia": "c.sql", "migracao": "m.sql", "trava_maxima": "1"}`,
		`{"copia": "c.sql", "migracao": "m.sql", "espera": {"t": {"mudam": ["valor * 100"]}}}`,
		`{"copia": "c.sql", "migracao": "m.sql", "espera": {"t": {"mudam": ["a = 1", "A = 2"]}}}`,
	} {
		if _, err := ler(ruim); err == nil {
			t.Errorf("aceitou %s", ruim)
		}
	}
}
