package banco_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/arthurhrc/antessala/internal/apoio"
	"github.com/arthurhrc/antessala/internal/banco"
)

func TestMain(m *testing.M) { apoio.Rodar(m) }

func recusa(t *testing.T, endereco, motivo string) {
	t.Helper()
	err := banco.ConferirDescartavel(t.Context(), endereco)
	if err == nil || !strings.Contains(err.Error(), motivo) {
		t.Fatalf("quero recusa por %q, veio %v", motivo, err)
	}
}

func TestSoAceitaBancoMarcadoELivre(t *testing.T) {
	bd := apoio.Banco(t, false, "create table t (id int)")
	recusa(t, bd, "não está marcado")
	nome := apoio.Valor(t, bd, "select current_database()")
	apoio.SQL(t, bd, "comment on database "+nome+" is 'banco nada descartavel'")
	recusa(t, bd, "não está marcado")
	apoio.SQL(t, bd, "comment on database "+nome+" is 'descartavel'")
	if err := banco.ConferirDescartavel(t.Context(), bd); err != nil {
		t.Fatal(err)
	}
	c, err := pgx.Connect(t.Context(), bd)
	if err != nil {
		t.Fatal(err)
	}
	recusa(t, bd, "outra(s) conexão(ões)")
	_ = c.Close(context.Background())
	recusa(t, strings.Replace(bd, "/"+nome, ",10.0.0.1:5432/"+nome, 1), "mais de um servidor")
}

func TestSemSenha(t *testing.T) {
	const url = "postgres://ana:s%40nha@db.exemplo:5432/loja"
	s := banco.SemSenha("falhou em "+url+" com s@nha; outro: postgresql+psycopg://x:y@z/w postgresql://a:b@c/d", url)
	for _, ruim := range []string{"s%40nha", "s@nha", ":b@"} {
		if strings.Contains(s, ruim) {
			t.Errorf("vazou %q em %q", ruim, s)
		}
	}
}

func restaurar(t *testing.T, bd, dump string) ([]string, error) {
	t.Helper()
	arquivo := filepath.Join(t.TempDir(), "copia.sql")
	if err := os.WriteFile(arquivo, []byte(dump), 0o600); err != nil {
		t.Fatal(err)
	}
	return banco.Restaurar(t.Context(), bd, arquivo)
}

func TestRestauraDumpDeOutroServidor(t *testing.T) {
	bd := apoio.Banco(t, false, "")
	avisos, err := restaurar(t, bd, "SET parametro_do_futuro = 0;\ncreate table t (id int, nome text);\n"+
		"alter table t owner to \"dona da loja\";\ncopy t from stdin;\n1\ta;b\n2\t\\N\n\\.\ngrant select on t to \"dona da loja\", leitor;\n")
	if err != nil || len(avisos) != 3 {
		t.Fatal(avisos, err)
	}
	if s := apoio.Valor(t, bd, "select string_agg(coalesce(nome, 'nulo'), ',' order by id) from t"); s != "a;b,nulo" {
		t.Fatal(s)
	}
}

func TestDumpQuebradoNaoPassa(t *testing.T) {
	bd := apoio.Banco(t, false, "")
	for dump, motivo := range map[string]string{
		"create table a (id int);\ncopy a from stdin;\n1\n": "incompleto",
		"select 1;\ninsert into nada values (1);":           "linha 2",
		"\x1f\x8b": "gzip",
	} {
		if _, err := restaurar(t, bd, dump); err == nil || !strings.Contains(err.Error(), motivo) {
			t.Errorf("quero %q, veio %v", motivo, err)
		}
	}
}

// Os formatos binários dependem das ferramentas do PostgreSQL, que o servidor
// temporário não traz.
func TestDumpBinario(t *testing.T) {
	saida, err := exec.Command("pg_dump", "--version").Output()
	if err != nil {
		t.Skip("pg_dump não está instalado")
	}
	versao, _ := strconv.Atoi(string(regexp.MustCompile(`\d+`).Find(saida)))
	origem, parar, err := banco.Temporario(versao)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parar() }()
	apoio.SQL(t, origem, "create table t (id int primary key); insert into t select generate_series(1, 1000)")
	arquivo := filepath.Join(t.TempDir(), "copia.dump")
	if s, err := exec.Command("pg_dump", "--format=custom", "--file="+arquivo, origem).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, s)
	}
	bd := apoio.Banco(t, false, "")
	if _, err := banco.Restaurar(t.Context(), bd, arquivo); err != nil {
		t.Fatal(err)
	}
	if s := apoio.Valor(t, bd, "select count(*)::text from t"); s != "1000" {
		t.Fatal(s)
	}
}
