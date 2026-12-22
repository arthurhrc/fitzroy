package roteiro

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func ler(t *testing.T, sql string) (cmds []Comando, dados []string) {
	t.Helper()
	l := Novo(strings.NewReader(sql))
	for {
		c, err := l.Proximo()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if c.Dados != nil {
			b, err := io.ReadAll(c.Dados)
			if err != nil {
				t.Fatal(err)
			}
			dados = append(dados, string(b))
		}
		cmds = append(cmds, c)
	}
}

func TestPontoEVirgulaQueNaoSepara(t *testing.T) {
	for nome, sql := range map[string]string{
		"texto":            `select 'a;b''c;'`,
		"texto com escape": `select E'a\';b'`,
		"identificador":    `select "a;b"`,
		"cifrão":           "do $x$ begin; $$;$$; end $x$",
		"cifrão vazio":     "do $$ begin; end $$",
		"parâmetro":        `prepare p as select $1`,
		"comentário":       "select 1 -- a;b\n + 1",
		"bloco aninhado":   "select /* a; /* b; */ c; */ 1",
		"regra":            "create rule r as on insert to t do also (select 1; select 2)",
		"corpo atomic":     "create or replace function f() returns int begin atomic select 1; select case when true then 1 end; end",
	} {
		cmds, _ := ler(t, "select 0;\n"+sql+";\nselect 9;")
		if len(cmds) != 3 || cmds[1].Texto != sql {
			t.Errorf("%s: %+v", nome, cmds)
		}
	}
}

func TestDumpComCopy(t *testing.T) {
	cmds, dados := ler(t, string(rune(0xFEFF))+"\\restrict abc\n-- começo;\nCOPY public.t (id, nome) FROM stdin;\n1\ta;b'\n2\t\\N\n\\.\n\nselect 2;\r\n\\unrestrict abc\n")
	if len(cmds) != 2 || dados[0] != "1\ta;b'\n2\t\\N\n" {
		t.Fatalf("%+v %q", cmds, dados)
	}
	if cmds[0].Linha != 3 || cmds[1].Linha != 8 {
		t.Fatalf("linhas %d e %d", cmds[0].Linha, cmds[1].Linha)
	}
}

func TestDadosNaoLidosSaoDescartados(t *testing.T) {
	l := Novo(strings.NewReader("copy t from stdin;\n1\n\\.\nselect 2;"))
	_, _ = l.Proximo()
	if c, err := l.Proximo(); err != nil || c.Texto != "select 2" {
		t.Fatal(c, err)
	}
}

func TestRecusaArquivoQuebrado(t *testing.T) {
	for _, sql := range []string{"\\connect producao\n", "select 'aberto;", "select $$ aberto;", "/* aberto"} {
		if _, err := Novo(strings.NewReader(sql)).Proximo(); err == nil || errors.Is(err, io.EOF) {
			t.Errorf("%q: %v", sql, err)
		}
	}
	l := Novo(strings.NewReader("copy t from stdin;\n1\n"))
	c, _ := l.Proximo()
	if _, err := io.ReadAll(c.Dados); err == nil {
		t.Error("COPY sem fim passou")
	}
}

func TestSemValores(t *testing.T) {
	for sql, quero := range map[string]string{
		`alter table "Pedido" alter x type int`:  `alter table "Pedido" …`,
		"select 'segredo'":                       "select …",
		"select 42":                              "select …",
		"do $$ segredo $$":                       "do …",
		"-- segredo\nupdate t set a = 'segredo'": "update t set …",
		"insert into t(a) values (1)":            "insert into …",
	} {
		if s := (Comando{Texto: sql}).SemValores(); s != quero {
			t.Errorf("%q virou %q", sql, s)
		}
	}
}

func TestPalavrasIgnoramComentario(t *testing.T) {
	c := Comando{Texto: "/* x */ -- y\n create  index\nconcurrently i on t(a)"}
	if c.Palavras(3) != "CREATE INDEX CONCURRENTLY" {
		t.Fatal(c.Palavras(3))
	}
}
