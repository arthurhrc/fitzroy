package ensaio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arthurhrc/antessala/internal/banco"
	"github.com/arthurhrc/antessala/internal/roteiro"
)

type execucao struct {
	passos []Passo
	travas travas
	falha  string
}

type chaveDaTrava struct{ tabela, modo string }

// travas guarda a retenção mais longa de cada modo em cada tabela.
type travas map[chaveDaTrava]Trava

func (ts travas) anotar(t Trava) {
	k := chaveDaTrava{t.Tabela, t.Modo}
	if atual, ok := ts[k]; !ok || t.Duracao > atual.Duracao {
		ts[k] = t
	}
}

// migrarSQL roda o arquivo comando a comando. Cada comando solto vai dentro de
// uma transação só dele: o efeito é o mesmo do psql, e antes do COMMIT dá para
// ler no próprio processo todas as travas que ele segurou.
func migrarSQL(ctx context.Context, c *pgx.Conn, p *Plano, nomes map[int64]string, resumir func(roteiro.Comando) string, semValores bool) (*execucao, error) {
	f, err := os.Open(p.Migracao)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	x := &execucao{travas: travas{}}
	// Travas da transação em curso, com a hora em que o comando que as pediu começou.
	abertas := map[chaveDaTrava]Trava{}
	desde := map[chaveDaTrava]time.Time{}
	ler := func(inicio time.Time, onde string) error {
		linhas, err := c.Query(ctx, `select relation::int8, mode from pg_locks
			where pid = pg_backend_pid() and locktype = 'relation' and granted`)
		if err != nil {
			return err
		}
		var oid int64
		var modo string
		_, err = pgx.ForEachRow(linhas, []any{&oid, &modo}, func() error {
			nome, ok := nomes[oid]
			if !ok || modo == "AccessShareLock" {
				return nil
			}
			k := chaveDaTrava{nome, modo}
			if _, ok := abertas[k]; !ok {
				abertas[k] = Trava{Tabela: nome, Modo: modo, Onde: onde}
				desde[k] = inicio
			}
			return nil
		})
		return err
	}
	soltar := func() {
		fim := time.Now()
		for k, t := range abertas {
			t.Duracao = fim.Sub(desde[k])
			x.travas.anotar(t)
		}
		clear(abertas)
		clear(desde)
	}
	sql := func(s string) error { return c.PgConn().Exec(ctx, s).Close() }

	if p.TransacaoUnica {
		if err := sql("begin"); err != nil {
			return nil, err
		}
	}
	l := roteiro.Novo(f)
	for {
		cmd, err := l.Proximo()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("migração: %w", err)
		}
		onde := fmt.Sprintf("linha %d: %s", cmd.Linha, resumir(cmd))
		inicio := time.Now()
		solto := c.PgConn().TxStatus() == 'I'
		if solto && podeEnvolver(cmd) {
			if err = sql("begin"); err != nil {
				return nil, err
			}
			err = banco.Executar(ctx, c, cmd)
			var e *pgconn.PgError
			switch {
			case err == nil:
				if err = ler(inicio, onde); err == nil {
					err = sql("commit")
				}
			case errors.As(err, &e) && e.Code == "25001":
				// Comandos como CREATE INDEX CONCURRENTLY recusam transação.
				if err = sql("rollback"); err == nil {
					inicio = time.Now()
					err = banco.Executar(ctx, c, cmd)
				}
			}
		} else {
			err = banco.Executar(ctx, c, cmd)
			if err == nil && c.PgConn().TxStatus() == 'T' {
				err = ler(inicio, onde)
			}
		}
		x.passos = append(x.passos, Passo{cmd.Linha, resumir(cmd), time.Since(inicio)})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			soltar()
			x.falha = fmt.Sprintf("a migração falhou na linha %d: %s", cmd.Linha, mensagem(err, semValores))
			return x, nil
		}
		if c.PgConn().TxStatus() == 'I' {
			soltar()
		}
	}
	if p.TransacaoUnica && len(x.passos) > 0 && c.PgConn().TxStatus() == 'T' {
		inicio := time.Now()
		err := sql("commit")
		x.passos = append(x.passos, Passo{Resumo: "COMMIT", Duracao: time.Since(inicio)})
		soltar()
		if err != nil {
			x.falha = "a migração falhou no COMMIT: " + mensagem(err, semValores)
		}
		return x, nil
	}
	if c.PgConn().TxStatus() != 'I' {
		soltar()
		x.falha = "o arquivo termina com uma transação aberta; sem COMMIT, nada depois do BEGIN é gravado"
	}
	return x, nil
}

// semMensagem troca o texto do erro, que costuma citar valores da linha.
func semMensagem(e *pgconn.PgError) string {
	s := "erro " + e.Code + " do PostgreSQL"
	for _, x := range [][2]string{{"tabela", e.TableName}, {"coluna", e.ColumnName}, {"restrição", e.ConstraintName}} {
		if x[1] != "" {
			s += ", " + x[0] + " " + x[1]
		}
	}
	return s
}

func mensagem(err error, semValores bool) string {
	var e *pgconn.PgError
	if !errors.As(err, &e) {
		return err.Error()
	}
	if semValores {
		return semMensagem(e)
	}
	s := e.Message
	if e.Detail != "" {
		s += " (" + e.Detail + ")"
	}
	return s
}

// DO e CALL podem ter COMMIT dentro, e isso só funciona fora de transação.
func podeEnvolver(c roteiro.Comando) bool {
	return !slices.Contains([]string{"BEGIN", "START", "COMMIT", "END", "ROLLBACK", "ABORT", "DO", "CALL", "VACUUM"}, c.Palavras(1))
}

// vigiar observa de fora as travas dos outros processos no mesmo banco, até o
// contexto acabar. Uma trava mais curta que o intervalo pode escapar.
func vigiar(ctx context.Context, c *pgx.Conn, nomes map[int64]string, resumir func(roteiro.Comando) string) (travas, error) {
	type retencao struct {
		pid int32
		k   chaveDaTrava
	}
	type visto struct {
		primeira, ultima time.Time
		onde             string
	}
	ts := travas{}
	vivas := map[retencao]*visto{}
	fechar := func(k retencao, v *visto) {
		ts.anotar(Trava{Tabela: k.k.tabela, Modo: k.k.modo, Duracao: v.ultima.Sub(v.primeira), Onde: v.onde})
		delete(vivas, k)
	}
	for ctx.Err() == nil {
		agora := time.Now()
		linhas, err := c.Query(ctx, `select l.pid, l.relation::int8, l.mode, coalesce(a.query, '')
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.locktype = 'relation' and l.granted and l.pid <> pg_backend_pid()
				and l.mode <> 'AccessShareLock' and a.datname = current_database()
				and coalesce(a.backend_type, 'client backend') = 'client backend'`)
		if err != nil {
			break
		}
		var pid int32
		var oid int64
		var modo, consulta string
		_, err = pgx.ForEachRow(linhas, []any{&pid, &oid, &modo, &consulta}, func() error {
			nome, ok := nomes[oid]
			if !ok {
				return nil
			}
			k := retencao{pid, chaveDaTrava{nome, modo}}
			if vivas[k] == nil {
				vivas[k] = &visto{primeira: agora, onde: resumir(roteiro.Comando{Texto: consulta})}
			}
			vivas[k].ultima = agora
			return nil
		})
		if err != nil {
			break
		}
		for k, v := range vivas {
			if v.ultima != agora {
				fechar(k, v)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Millisecond):
		}
	}
	for k, v := range vivas {
		fechar(k, v)
	}
	if ctx.Err() == nil {
		return ts, errors.New("a conexão que observa as travas caiu")
	}
	return ts, nil
}

func migrarComando(ctx context.Context, p *Plano, saida io.Writer) (*execucao, error) {
	amb, err := ambiente(os.Environ(), p.Copia, p.Variaveis)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, p.Comando[0], p.Comando[1:]...)
	cmd.Dir, cmd.Env = p.pasta, amb
	filtro := &semSenha{w: saida, endereco: p.Copia}
	cmd.Stdout, cmd.Stderr = filtro, filtro
	inicio := time.Now()
	err = cmd.Run()
	filtro.fechar()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	x := &execucao{travas: travas{}, passos: []Passo{{Resumo: banco.SemSenha(strings.Join(p.Comando, " "), p.Copia), Duracao: time.Since(inicio)}}}
	var saiu *exec.ExitError
	if errors.As(err, &saiu) {
		x.falha = fmt.Sprintf("o comando da migração terminou com código %d", saiu.ExitCode())
		return x, nil
	}
	return x, err
}

var (
	enderecoPG = regexp.MustCompile(`(?i)^(postgres(?:ql)?(?:\+\w+)?)://`)
	citaPG     = regexp.MustCompile(`(?i)postgres(ql)?(\+\w+)?://|\b(host|hostaddr|server)\s*=`)
)

// ambiente aponta o comando para a cópia. Todo endereço de PostgreSQL herdado é
// trocado: um DIRECT_URL esquecido levaria a migração para o banco de verdade.
func ambiente(herdado []string, endereco string, extras []string) ([]string, error) {
	cfg, err := pgconn.ParseConfig(endereco)
	if err != nil {
		return nil, err
	}
	_, resto, _ := strings.Cut(endereco, "://")
	var amb []string
	for _, kv := range herdado {
		nome, valor, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(nome), "PG") {
			continue
		}
		if m := enderecoPG.FindStringSubmatch(valor); m != nil {
			kv = nome + "=" + m[1] + "://" + resto
		} else if citaPG.MatchString(valor) {
			continue
		}
		amb = append(amb, kv)
	}
	for _, nome := range append([]string{"DATABASE_URL"}, extras...) {
		amb = append(amb, nome+"="+endereco)
	}
	return append(amb, "PGHOST="+cfg.Host, "PGPORT="+strconv.Itoa(int(cfg.Port)), "PGUSER="+cfg.User,
		"PGPASSWORD="+cfg.Password, "PGDATABASE="+cfg.Database), nil
}

// semSenha repassa a saída do comando linha a linha, sem a senha da cópia.
type semSenha struct {
	w        io.Writer
	endereco string
	resto    []byte
}

func (s *semSenha) Write(p []byte) (int, error) {
	s.resto = append(s.resto, p...)
	if i := bytes.LastIndexByte(s.resto, '\n'); i >= 0 {
		_, _ = io.WriteString(s.w, banco.SemSenha(string(s.resto[:i+1]), s.endereco))
		s.resto = append([]byte(nil), s.resto[i+1:]...)
	}
	return len(p), nil
}

func (s *semSenha) fechar() {
	if len(s.resto) > 0 {
		_, _ = io.WriteString(s.w, banco.SemSenha(string(s.resto), s.endereco)+"\n")
	}
}
