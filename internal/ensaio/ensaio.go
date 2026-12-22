package ensaio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arthurhrc/antessala/internal/banco"
	"github.com/arthurhrc/antessala/internal/roteiro"
)

type Opcoes struct {
	Amostra int // exemplos guardados por problema
	// SemValores deixa no laudo só contagens e nomes, para ele poder ir a um
	// log de CI mesmo quando a cópia tem dados pessoais.
	SemValores bool
	// Andamento recebe o progresso e a saída do comando da migração.
	Andamento io.Writer
}

// Ensaiar roda a migração na cópia e devolve o laudo. Um erro significa que o
// ensaio não aconteceu; uma migração ruim é um laudo com problemas.
func Ensaiar(ctx context.Context, p *Plano, o Opcoes) (l *Laudo, err error) {
	// O endereço pode mudar para o do servidor temporário; os dois têm senha.
	original := p.Copia
	if o.SemValores {
		o.Amostra = 0
	}
	copia := *p
	p = &copia
	defer func() {
		if err != nil {
			texto := err.Error()
			var e *pgconn.PgError
			if o.SemValores && errors.As(err, &e) {
				texto = strings.ReplaceAll(texto, e.Message, semMensagem(e))
			}
			err = &erroSemSenha{banco.SemSenha(banco.SemSenha(texto, original), p.Copia), err}
		}
	}()
	l = &Laudo{Nome: p.Nome, Limite: p.limite}
	if banco.EhURL(p.Copia) {
		if err := banco.ConferirDescartavel(ctx, p.Copia); err != nil {
			return nil, err
		}
	} else {
		fmt.Fprintf(o.Andamento, "subindo um PostgreSQL %d temporário\n", p.Postgres)
		endereco, parar, err := banco.Temporario(p.Postgres)
		if err != nil {
			return nil, err
		}
		defer func() {
			if erro := parar(); erro != nil {
				fmt.Fprintln(o.Andamento, "aviso:", erro)
			}
		}()
		fmt.Fprintln(o.Andamento, "restaurando a cópia")
		if l.Notas, err = banco.Restaurar(ctx, endereco, p.Copia); err != nil {
			return nil, err
		}
		l.Copia = filepath.Base(p.Copia)
		p.Copia = endereco
	}

	c, err := pgx.Connect(ctx, p.Copia)
	if err != nil {
		return nil, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	if l.Copia == "" {
		l.Copia = "banco " + c.Config().Database + " em " + c.Config().Host
	}
	if err := c.QueryRow(ctx, "select split_part(current_setting('server_version'), ' ', 1)").Scan(&l.Versao); err != nil {
		return nil, err
	}
	var sobrou bool
	if err := c.QueryRow(ctx, "select exists (select from pg_namespace where nspname = $1)", esquema).Scan(&sobrou); err != nil {
		return nil, err
	}
	if sobrou {
		return nil, fmt.Errorf("a cópia já tem o esquema %q, de um ensaio interrompido; comece de uma cópia nova", esquema)
	}

	fmt.Fprintln(o.Andamento, "tirando o retrato de antes")
	antes, err := fotografar(ctx, c)
	if err != nil {
		return nil, err
	}
	defer func() {
		if _, erro := c.Exec(context.WithoutCancel(ctx), "drop schema "+esquema+" cascade"); erro != nil {
			fmt.Fprintf(o.Andamento, "aviso: o esquema %s ficou para trás: %v\n", esquema, erro)
		}
	}()
	if len(antes) == 0 {
		return nil, errors.New("a cópia não tem nenhuma tabela")
	}
	if err := p.conferirEspera(ctx, c, antes); err != nil {
		return nil, err
	}

	fmt.Fprintln(o.Andamento, "rodando a migração")
	x, escreveu, err := p.migrar(ctx, c, o)
	if err != nil {
		return nil, err
	}
	l.Migracao = x.passos[0].Resumo
	if p.Migracao != "" {
		l.Migracao = filepath.Base(p.Migracao)
	}
	l.Passos = x.passos
	for _, s := range x.passos {
		l.Duracao += s.Duracao
	}
	l.travas(x.travas)
	if x.falha != "" {
		l.Parou = true
		l.Problemas = append([]Problema{{Texto: x.falha}}, l.Problemas...)
		return l, nil
	}
	if !escreveu {
		// Um comando que ignora DATABASE_URL pode ter migrado outro banco.
		if len(p.Comando) > 0 {
			return nil, errors.New("o comando terminou sem gravar nada na cópia; confira se ele lê DATABASE_URL e em que banco ele gravou")
		}
		l.Notas = append(l.Notas, "a migração não gravou nada")
	}

	fmt.Fprintln(o.Andamento, "comparando")
	return l, comparar(ctx, c, p, antes, l, o.Amostra)
}

type erroSemSenha struct {
	texto string
	causa error
}

func (e *erroSemSenha) Error() string { return e.texto }
func (e *erroSemSenha) Unwrap() error { return e.causa }

func (p *Plano) migrar(ctx context.Context, c *pgx.Conn, o Opcoes) (x *execucao, escreveu bool, err error) {
	nomes, err := nomesDasTabelas(ctx, c)
	if err != nil {
		return nil, false, err
	}
	const transacoes = "select txid_snapshot_xmax(txid_current_snapshot())"
	var de, ate int64
	if err := c.QueryRow(ctx, transacoes).Scan(&de); err != nil {
		return nil, false, err
	}

	resumir, saida := roteiro.Comando.Resumo, o.Andamento
	if o.SemValores {
		resumir, saida = roteiro.Comando.SemValores, io.Discard
	}
	vigia, err := pgx.Connect(ctx, p.Copia)
	if err != nil {
		return nil, false, err
	}
	defer vigia.Close(context.WithoutCancel(ctx))
	ctxVigia, parar := context.WithCancel(ctx)
	type resultado struct {
		ts  travas
		err error
	}
	fim := make(chan resultado, 1)
	go func() {
		ts, err := vigiar(ctxVigia, vigia, nomes, resumir)
		fim <- resultado{ts, err}
	}()

	if p.Migracao != "" {
		var cfg *pgx.ConnConfig
		if cfg, err = pgx.ParseConfig(p.Copia); err != nil {
			parar()
			<-fim
			return nil, false, err
		}
		// A migração pode ter um DISCARD ALL, que apagaria comandos preparados.
		cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
		var m *pgx.Conn
		if m, err = pgx.ConnectConfig(ctx, cfg); err == nil {
			x, err = migrarSQL(ctx, m, p, nomes, resumir, o.SemValores)
			_ = m.Close(context.WithoutCancel(ctx))
		}
	} else {
		x, err = migrarComando(ctx, p, saida)
	}
	parar()
	visto := <-fim
	if err != nil {
		return nil, false, err
	}
	if visto.err != nil {
		return nil, false, visto.err
	}
	for _, t := range visto.ts {
		x.travas.anotar(t)
	}
	if len(x.passos) == 0 {
		return nil, false, errors.New("o arquivo da migração não tem nenhum comando")
	}
	if err := c.QueryRow(ctx, transacoes).Scan(&ate); err != nil {
		return nil, false, err
	}
	return x, ate > de, nil
}

func nomesDasTabelas(ctx context.Context, c *pgx.Conn) (map[int64]string, error) {
	linhas, err := c.Query(ctx, `select c.oid::int8, n.nspname, c.relname from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p', 'm') and n.nspname !~ '^pg_' and n.nspname not in ('information_schema', $1)`, esquema)
	if err != nil {
		return nil, err
	}
	nomes := map[int64]string{}
	var oid int64
	var esq, nome string
	_, err = pgx.ForEachRow(linhas, []any{&oid, &esq, &nome}, func() error {
		nomes[oid] = exibir(esq, nome)
		return nil
	})
	return nomes, err
}

func (l *Laudo) travas(ts travas) {
	for _, t := range ts {
		l.Travas = append(l.Travas, t)
	}
	slices.SortFunc(l.Travas, func(a, b Trava) int {
		// Primeiro o que bloqueia, do mais longo para o mais curto.
		if (a.Bloqueia() == "") != (b.Bloqueia() == "") {
			if a.Bloqueia() == "" {
				return 1
			}
			return -1
		}
		if a.Duracao != b.Duracao {
			return int(b.Duracao - a.Duracao)
		}
		return strings.Compare(a.Tabela+a.Modo, b.Tabela+b.Modo)
	})
	for _, t := range l.Bloqueantes() {
		if t.Duracao > l.Limite {
			l.Problemas = append(l.Problemas, Problema{Tabela: t.Tabela, Texto: fmt.Sprintf(
				"%s bloqueada por %s, acima do limite de %s (%s)", t.Bloqueia(), Tempo(t.Duracao), Tempo(l.Limite), t.Onde)})
		}
	}
}
