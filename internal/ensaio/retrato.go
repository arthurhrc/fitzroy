package ensaio

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// esquema guarda a cópia das tabelas como eram antes da migração.
const esquema = "antessala"

type coluna struct {
	num  int16
	nome string
	tipo string // como o usuário escreveu, para exibir
	base string // sem domínio nem precisão, para saber como comparar
	// guardar é o tipo no retrato. Tipos criados pelo usuário viram texto:
	// se o retrato dependesse deles, a migração não conseguiria removê-los.
	guardar string
}

type tabela struct {
	oid       int64
	esq, nome string
	tipo      string // r para comum, p para particionada
	arquivo   int64  // troca quando a tabela é reescrita
	chave     []int16
	colunas   []coluna
	linhas    int64
}

func (t *tabela) exibir() string { return exibir(t.esq, t.nome) }

func exibir(esq, nome string) string {
	if esq == "public" {
		return nome
	}
	return esq + "." + nome
}

func id(partes ...string) string { return pgx.Identifier(partes).Sanitize() }

// origem é a tabela na cláusula FROM. Filhas por herança são lidas sozinhas.
func (t *tabela) origem() string {
	if t.tipo == "r" {
		return "only " + id(t.esq, t.nome)
	}
	return id(t.esq, t.nome)
}

func (t *tabela) guardada() string { return id(esquema, fmt.Sprintf("t%d", t.oid)) }

func (t *tabela) coluna(num int16) *coluna {
	for i := range t.colunas {
		if t.colunas[i].num == num {
			return &t.colunas[i]
		}
	}
	return nil
}

func (t *tabela) colunaPorNome(nome string) *coluna {
	for i := range t.colunas {
		if t.colunas[i].nome == nome {
			return &t.colunas[i]
		}
	}
	return nil
}

func catalogo(ctx context.Context, tx pgx.Tx) ([]*tabela, error) {
	linhas, err := tx.Query(ctx, `
		select c.oid::int8, n.nspname, c.relname, c.relkind::text, c.relfilenode::int8,
			coalesce((select array_agg(u.k order by u.o) from unnest(i.indkey::int2[]) with ordinality u(k, o)
				where u.o <= i.indnkeyatts), '{}')
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_index i on i.indrelid = c.oid and i.indisprimary
		where c.relkind in ('r', 'p') and not c.relispartition
			and n.nspname !~ '^pg_' and n.nspname not in ('information_schema', $1)
			and not exists (select from pg_depend d
				where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		order by n.nspname, c.relname`, esquema)
	if err != nil {
		return nil, err
	}
	tabelas, err := pgx.CollectRows(linhas, func(r pgx.CollectableRow) (*tabela, error) {
		t := &tabela{}
		return t, r.Scan(&t.oid, &t.esq, &t.nome, &t.tipo, &t.arquivo, &t.chave)
	})
	if err != nil {
		return nil, err
	}
	porOID := map[int64]*tabela{}
	for _, t := range tabelas {
		porOID[t.oid] = t
	}
	linhas, err = tx.Query(ctx, `
		select a.attrelid::int8, a.attnum, a.attname, format_type(a.atttypid, a.atttypmod),
			format_type(b.oid, null),
			case when n.nspname = 'pg_catalog'
				then format_type(b.oid, case when t.typtype = 'd' then t.typtypmod else a.atttypmod end)
				else 'text' end
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid and c.relkind in ('r', 'p')
		join pg_type t on t.oid = a.atttypid
		join pg_type b on b.oid = case when t.typtype = 'd' then t.typbasetype else t.oid end
		join pg_namespace n on n.oid = b.typnamespace
		where a.attnum > 0 and not a.attisdropped
		order by a.attrelid, a.attnum`)
	if err != nil {
		return nil, err
	}
	var dona int64
	var c coluna
	_, err = pgx.ForEachRow(linhas, []any{&dona, &c.num, &c.nome, &c.tipo, &c.base, &c.guardar}, func() error {
		if t := porOID[dona]; t != nil {
			t.colunas = append(t.colunas, c)
		}
		return nil
	})
	return tabelas, err
}

// fotografar copia todas as tabelas para o esquema próprio, em um só instante.
func fotografar(ctx context.Context, c *pgx.Conn) ([]*tabela, error) {
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Sem isto, uma política de RLS esconderia linhas em silêncio.
	if _, err := tx.Exec(ctx, "set local row_security = off"); err != nil {
		return nil, err
	}
	tabelas, err := catalogo(ctx, tx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "create schema "+esquema); err != nil {
		return nil, err
	}
	for _, t := range tabelas {
		var campos []string
		for _, c := range t.colunas {
			campos = append(campos, fmt.Sprintf("%s::%s as %[1]s", id(c.nome), c.guardar))
		}
		r, err := tx.Exec(ctx, fmt.Sprintf("create table %s as select %s from %s",
			t.guardada(), strings.Join(campos, ", "), t.origem()))
		if err != nil {
			return nil, fmt.Errorf("retrato de %s: %w", t.exibir(), err)
		}
		t.linhas = r.RowsAffected()
	}
	return tabelas, tx.Commit(ctx)
}

// par liga uma tabela de antes à de depois. O identificador interno sobrevive a
// um RENAME; o nome sobrevive a um DROP seguido de CREATE.
type par struct {
	antes, depois *tabela
	colunas       [][2]*coluna
}

func (p *par) destino(nome string) *coluna {
	if p.depois == nil {
		return nil
	}
	return p.depois.colunaPorNome(nome)
}

func parear(antes, depois []*tabela) (pares []*par, novas []*tabela) {
	usadas := map[int64]bool{}
	for _, a := range antes {
		p := &par{antes: a}
		for _, d := range depois {
			if d.oid == a.oid {
				p.depois = d
				break
			}
			if d.esq == a.esq && d.nome == a.nome {
				p.depois = d
			}
		}
		pares = append(pares, p)
		if p.depois != nil {
			usadas[p.depois.oid] = true
			p.parearColunas()
		}
	}
	for _, d := range depois {
		if !usadas[d.oid] {
			novas = append(novas, d)
		}
	}
	return pares, novas
}

func (p *par) parearColunas() {
	for i := range p.antes.colunas {
		a := &p.antes.colunas[i]
		var d *coluna
		if p.antes.oid == p.depois.oid {
			d = p.depois.coluna(a.num)
		}
		if d == nil {
			d = p.depois.colunaPorNome(a.nome)
			// O nome pode ter ido para outra coluna que já existia antes.
			if d != nil && p.antes.oid == p.depois.oid && p.antes.coluna(d.num) != nil {
				d = nil
			}
		}
		if d != nil {
			p.colunas = append(p.colunas, [2]*coluna{a, d})
		}
	}
}

// chaves devolve os pares que formam a chave primária de antes, ou nada se ela
// não existe ou não sobreviveu.
func (p *par) chaves() (pares [][2]*coluna) {
	for _, num := range p.antes.chave {
		i := slices.IndexFunc(p.colunas, func(c [2]*coluna) bool { return c[0].num == num })
		if i < 0 {
			return nil
		}
		pares = append(pares, p.colunas[i])
	}
	return pares
}

// chaveUnica diz se o depois ainda garante uma linha por chave.
func (p *par) chaveUnica(chaves [][2]*coluna) bool {
	if len(p.depois.chave) != len(chaves) {
		return false
	}
	for _, c := range chaves {
		if !slices.Contains(p.depois.chave, c[1].num) {
			return false
		}
	}
	return true
}
