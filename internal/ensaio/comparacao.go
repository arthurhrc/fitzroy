package ensaio

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var numericos = []string{"smallint", "integer", "bigint", "numeric", "real", "double precision", "money"}
var temporais = []string{"date", "timestamp without time zone", "timestamp with time zone"}

// forma escreve um valor de modo que os dois lados possam ser comparados sem
// perder nada, mesmo quando o tipo mudou.
func forma(expr, base, outra string) string {
	switch {
	case slices.Contains(numericos, base) && slices.Contains(numericos, outra):
		if base == "real" || base == "double precision" {
			// O texto traz todos os dígitos; a conversão direta arredonda.
			return "(" + expr + ")::text::numeric"
		}
		return "(" + expr + ")::numeric"
	case base != outra && slices.Contains(temporais, base) && slices.Contains(temporais, outra):
		return "(" + expr + ")::timestamptz"
	}
	return "(" + expr + ")::text"
}

// formasDaRegra devolve o esperado e o obtido, na mesma forma.
func formasDaRegra(r regra, d *coluna) (esperado, obtido string) {
	alvo := "text"
	switch {
	case slices.Contains(numericos, d.base):
		alvo = "numeric"
	case slices.Contains(temporais, d.base):
		alvo = "timestamptz"
	}
	if alvo == "numeric" {
		return "(" + r.expressao + ")::numeric", forma(id(d.nome), d.base, "numeric")
	}
	return "(" + r.expressao + ")::" + alvo, id(d.nome) + "::" + alvo
}

type comparador struct {
	tx      pgx.Tx
	amostra int
	laudo   *Laudo
}

func (c *comparador) problema(p Problema) { c.laudo.Problemas = append(c.laudo.Problemas, p) }
func (c *comparador) nota(f string, a ...any) {
	c.laudo.Notas = append(c.laudo.Notas, fmt.Sprintf(f, a...))
}
func (c *comparador) confere(f string, a ...any) {
	c.laudo.Conferidas = append(c.laudo.Conferidas, fmt.Sprintf(f, a...))
}

func (c *comparador) contar(ctx context.Context, sql string) (n int64, err error) {
	return n, c.tx.QueryRow(ctx, sql).Scan(&n)
}

func (c *comparador) exemplos(ctx context.Context, sql string) ([]Exemplo, error) {
	linhas, err := c.tx.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(linhas, func(r pgx.CollectableRow) (e Exemplo, err error) {
		var a, b *string
		err = r.Scan(&e.Chave, &a, &b)
		e.De, e.Para = nulo(a), nulo(b)
		return
	})
}

func nulo(s *string) string {
	if s == nil {
		return "NULL"
	}
	if r := []rune(*s); len(r) > 160 {
		return string(r[:159]) + "…"
	}
	return *s
}

// comparar confere cada tabela de antes contra a de depois.
func comparar(ctx context.Context, c *pgx.Conn, p *Plano, antes []*tabela, l *Laudo, amostra int) error {
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Os dois lados viram texto na mesma sessão, com o mesmo formato.
	if _, err := tx.Exec(ctx, "set local row_security = off; set local timezone = 'UTC'"); err != nil {
		return err
	}
	depois, err := catalogo(ctx, tx)
	if err != nil {
		return err
	}
	cmp := &comparador{tx, amostra, l}
	pares, novas := parear(antes, depois)
	for _, par := range pares {
		if err := cmp.tabela(ctx, par, p.esperaDe(par.antes)); err != nil {
			return fmt.Errorf("comparação de %s: %w", par.antes.exibir(), err)
		}
	}
	for _, t := range novas {
		n, err := cmp.contar(ctx, "select count(*) from "+t.origem())
		if err != nil {
			return err
		}
		cmp.nota("%s: tabela nova, com %s", t.exibir(), Linhas(n))
	}
	return nil
}

func (p *Plano) esperaDe(t *tabela) Espera {
	if e, ok := p.Espera[t.exibir()]; ok {
		return e
	}
	return p.Espera[t.esq+"."+t.nome]
}

// conferirEspera pega erro de digitação antes de rodar a migração.
func (p *Plano) conferirEspera(ctx context.Context, c *pgx.Conn, antes []*tabela) error {
	for nome, e := range p.Espera {
		i := slices.IndexFunc(antes, func(t *tabela) bool { return nome == t.exibir() || nome == t.esq+"."+t.nome })
		if i < 0 {
			return fmt.Errorf("espera: a tabela %q não existe na cópia", nome)
		}
		t := antes[i]
		if len(t.chave) == 0 && (len(e.Mudam) > 0 || e.LinhasSomem != "" || e.LinhasAparecem != "") {
			return fmt.Errorf("espera: %s não tem chave primária, e sem ela não dá para ligar a linha de antes à de depois", nome)
		}
		for _, s := range e.ColunasSomem {
			if t.colunaPorNome(s) == nil {
				return fmt.Errorf("espera: %s não tem a coluna %q", nome, s)
			}
		}
		for _, s := range e.Mudam {
			r, _ := lerRegra(s)
			if _, err := c.Exec(ctx, fmt.Sprintf("select (%s) from %s limit 0", r.expressao, t.guardada())); err != nil {
				return fmt.Errorf("espera: %s: a regra %q não funciona: %w", nome, s, err)
			}
		}
		if e.LinhasSomem != "" {
			if _, err := c.Exec(ctx, fmt.Sprintf("select from %s where (%s) limit 0", t.guardada(), e.LinhasSomem)); err != nil {
				return fmt.Errorf("espera: %s: linhas_somem não funciona: %w", nome, err)
			}
		}
	}
	return nil
}

func (c *comparador) tabela(ctx context.Context, p *par, e Espera) error {
	nome := p.antes.exibir()
	if p.depois == nil {
		c.laudo.Tabelas = append(c.laudo.Tabelas, Tabela{Nome: nome, Antes: p.antes.linhas, Sumiram: p.antes.linhas, Sumiu: true})
		switch {
		case e.TabelaSome:
			c.confere("%s: a tabela sumiu, como declarado", nome)
		case p.antes.linhas == 0:
			c.nota("%s: a tabela sumiu, e estava vazia", nome)
		default:
			c.problema(Problema{Tabela: nome, Texto: "a tabela sumiu com " + Linhas(p.antes.linhas), Total: p.antes.linhas})
		}
		return nil
	}
	if e.TabelaSome {
		c.problema(Problema{Tabela: nome, Texto: "a tabela devia sumir e continua lá"})
	}
	if atual := p.depois.exibir(); atual != nome {
		c.nota("%s: a tabela agora se chama %s", nome, atual)
	}
	if p.antes.oid == p.depois.oid && p.antes.arquivo != p.depois.arquivo && p.antes.linhas > 0 {
		c.nota("%s: a tabela foi reescrita inteira; em produção o tempo cresce com o tamanho dela", nome)
	}
	if err := c.colunas(ctx, p, e); err != nil {
		return err
	}
	if chaves := p.chaves(); chaves != nil {
		return c.porChave(ctx, p, chaves, e)
	}
	if len(p.antes.chave) > 0 {
		c.nota("%s: a chave primária de antes não sobreviveu; comparada por conteúdo", nome)
	} else {
		c.nota("%s: sem chave primária; comparada por conteúdo, e uma linha alterada aparece como uma que sumiu e outra que surgiu", nome)
	}
	return c.porConteudo(ctx, p)
}

func (c *comparador) colunas(ctx context.Context, p *par, e Espera) error {
	nome := p.antes.exibir()
	ligadas := map[*coluna]*coluna{}
	chegou := map[int16]bool{}
	for _, par := range p.colunas {
		ligadas[par[0]] = par[1]
		chegou[par[1].num] = true
		if par[0].nome != par[1].nome {
			c.nota("%s: a coluna %s agora se chama %s", nome, par[0].nome, par[1].nome)
		}
		if par[0].tipo != par[1].tipo {
			c.nota("%s: %s mudou de %s para %s", nome, par[1].nome, par[0].tipo, par[1].tipo)
		}
	}
	for i := range p.antes.colunas {
		col := &p.antes.colunas[i]
		declarada := slices.Contains(e.ColunasSomem, col.nome)
		if d := ligadas[col]; d != nil {
			if declarada {
				c.problema(Problema{Tabela: nome, Texto: "a coluna " + col.nome + " devia sumir e continua lá"})
			}
			continue
		}
		n, err := c.contar(ctx, fmt.Sprintf("select count(%s) from %s", id(col.nome), p.antes.guardada()))
		if err != nil {
			return err
		}
		switch {
		case declarada:
			c.confere("%s: a coluna %s sumiu, como declarado", nome, col.nome)
		case n == 0:
			c.nota("%s: a coluna %s sumiu, e não tinha valor em nenhuma linha", nome, col.nome)
		default:
			c.problema(Problema{Tabela: nome, Texto: fmt.Sprintf("a coluna %s sumiu com %s", col.nome, plural(n, "valor", "valores")), Total: n})
		}
	}
	regras := map[string]bool{}
	for _, s := range e.Mudam {
		r, _ := lerRegra(s)
		regras[r.coluna] = true
	}
	for _, col := range p.depois.colunas {
		if !chegou[col.num] && !regras[col.nome] {
			c.nota("%s: a coluna %s (%s) é nova e nenhuma regra confere o valor dela", nome, col.nome, col.tipo)
		}
	}
	return nil
}

// verificacao é uma coluna comparada: com ela mesma ou com o que a regra diz.
type verificacao struct {
	coluna *coluna
	mudou  [2]*coluna
	regra  *regra
	total  int64
}

func (c *comparador) porChave(ctx context.Context, p *par, chaves [][2]*coluna, e Espera) error {
	nome := p.antes.exibir()
	var vs []*verificacao
	comRegra := map[string]bool{}
	for _, s := range e.Mudam {
		r, err := lerRegra(s)
		if err != nil {
			return err
		}
		comRegra[r.coluna] = true
		d := p.destino(r.coluna)
		if d == nil {
			c.problema(Problema{Tabela: nome, Texto: fmt.Sprintf("a coluna %s, da regra %q, não existe depois da migração", r.coluna, s)})
			continue
		}
		vs = append(vs, &verificacao{coluna: d, regra: &r})
	}
	for _, par := range p.colunas {
		ehChave := slices.ContainsFunc(chaves, func(k [2]*coluna) bool { return k[0] == par[0] })
		if !comRegra[par[1].nome] && !ehChave {
			vs = append(vs, &verificacao{coluna: par[1], mudou: par})
		}
	}

	// Cada lado vira uma subconsulta com nomes próprios, para uma regra só
	// enxergar as colunas da linha de antes.
	a := []string{"true as p"}
	d := []string{"true as p"}
	var juncao, ordem, rotulo, partA, partD []string
	for i, k := range chaves {
		fa, fd := forma(id(k[0].nome), k[0].base, k[1].base), forma(id(k[1].nome), k[1].base, k[0].base)
		a = append(a, fmt.Sprintf("%s as k%d", fa, i))
		d = append(d, fmt.Sprintf("%s as k%d", fd, i))
		partA, partD = append(partA, fa), append(partD, fd)
		juncao = append(juncao, fmt.Sprintf("a.k%d = d.k%[1]d", i))
		ordem = append(ordem, fmt.Sprintf("coalesce(a.k%d, d.k%[1]d)", i))
		rotulo = append(rotulo, fmt.Sprintf("%s || coalesce(a.k%d, d.k%[2]d)::text", texto(k[0].nome+" = "), i))
	}
	if !p.chaveUnica(chaves) {
		// A chave pode se repetir agora; a repetição conta como linha nova.
		a = append(a, "row_number() over (partition by "+strings.Join(partA, ", ")+") as n")
		d = append(d, "row_number() over (partition by "+strings.Join(partD, ", ")+") as n")
		juncao = append(juncao, "a.n = d.n")
	}
	totais := []string{"count(d.p)"}
	var alguma []string
	for i, v := range vs {
		var va, vd string
		if v.regra != nil {
			va, vd = formasDaRegra(*v.regra, v.coluna)
		} else {
			va = forma(id(v.mudou[0].nome), v.mudou[0].base, v.mudou[1].base)
			vd = forma(id(v.mudou[1].nome), v.mudou[1].base, v.mudou[0].base)
		}
		a = append(a, fmt.Sprintf("%s as v%d", va, i))
		d = append(d, fmt.Sprintf("%s as v%d", vd, i))
		cond := fmt.Sprintf("a.p and d.p and a.v%d is distinct from d.v%[1]d", i)
		totais = append(totais, "count(*) filter (where "+cond+")")
		if v.regra == nil {
			alguma = append(alguma, cond)
		}
	}
	somem, aparecem := "false", "false"
	if e.LinhasSomem != "" {
		somem = "coalesce((" + e.LinhasSomem + "), false)"
	}
	if e.LinhasAparecem != "" {
		aparecem = "coalesce((" + e.LinhasAparecem + "), false)"
	}
	a = append(a, somem+" as s")
	d = append(d, aparecem+" as s")
	if len(alguma) == 0 {
		alguma = []string{"false"}
	}
	const sumiu, surgiu, ficou = "d.p is null and not a.s", "a.p is null and not d.s", "a.p and d.p and a.s"
	for _, s := range []string{strings.Join(alguma, " or "), "d.p is null", "a.p is null", sumiu, surgiu, ficou} {
		totais = append(totais, "count(*) filter (where "+s+")")
	}
	juntas := func(extraA, extraD string) string {
		return fmt.Sprintf(" from (select %s%s from %s t) a full join (select %s%s from %s t) d on %s",
			strings.Join(a, ", "), extraA, p.antes.guardada(), strings.Join(d, ", "), extraD, p.depois.origem(), strings.Join(juncao, " and "))
	}

	ns := make([]int64, len(totais))
	alvos := make([]any, len(ns))
	for i := range ns {
		alvos[i] = &ns[i]
	}
	if err := c.tx.QueryRow(ctx, "select "+strings.Join(totais, ", ")+juntas("", "")).Scan(alvos...); err != nil {
		return err
	}
	for i, v := range vs {
		v.total = ns[1+i]
	}
	resto := ns[1+len(vs):]
	c.laudo.Tabelas = append(c.laudo.Tabelas, Tabela{Nome: nome, Antes: p.antes.linhas, Depois: ns[0],
		Mudaram: resto[0], Sumiram: resto[1], Surgiram: resto[2]})

	chave := strings.Join(rotulo, " || ', ' || ")
	buscar := func(de, para, cond, extraA, extraD string) ([]Exemplo, error) {
		return c.exemplos(ctx, fmt.Sprintf("select %s, %s, %s%s where %s order by %s limit %d",
			chave, de, para, juntas(extraA, extraD), cond, strings.Join(ordem, ", "), c.amostra))
	}
	for i, v := range vs {
		if v.total == 0 {
			if v.regra != nil {
				c.confere("%s: %s = %s em %s", nome, v.coluna.nome, v.regra.expressao, Linhas(ns[0]-resto[2]))
			}
			continue
		}
		pr := Problema{Tabela: nome, Total: v.total, Rotulos: [2]string{"antes", "depois"}}
		switch {
		case v.regra != nil:
			pr.Rotulos = [2]string{"esperado", "obtido"}
			pr.Texto = fmt.Sprintf("%s não é %s em %s", v.coluna.nome, v.regra.expressao, Linhas(v.total))
		case v.mudou[0].tipo != v.mudou[1].tipo:
			pr.Texto = fmt.Sprintf("%s passou de %s para %s e o valor mudou em %s", v.coluna.nome, v.mudou[0].tipo, v.mudou[1].tipo, Linhas(v.total))
		default:
			pr.Texto = fmt.Sprintf("%s mudou em %s", v.coluna.nome, Linhas(v.total))
		}
		var err error
		if pr.Exemplos, err = buscar(mostrar("a", i, v), mostrar("d", i, v),
			fmt.Sprintf("a.p and d.p and a.v%d is distinct from d.v%[1]d", i), "", ""); err != nil {
			return err
		}
		c.problema(pr)
	}
	for _, x := range []struct {
		n                       int64
		cond, texto, de, rotulo string
	}{
		{resto[3], sumiu, concorda(resto[3], "sumiu ", "sumiram ") + Linhas(resto[3]), "a.linha", "era"},
		{resto[4], surgiu, concorda(resto[4], "surgiu ", "surgiram ") + Linhas(resto[4]), "d.linha", "é"},
		{resto[5], ficou, Linhas(resto[5]) + concorda(resto[5], " devia sumir e continua lá", " deviam sumir e continuam lá"), "d.linha", "é"},
	} {
		if x.n == 0 {
			continue
		}
		ex, err := buscar(x.de, "''", x.cond, ", (t.*)::text as linha", ", (t.*)::text as linha")
		if err != nil {
			return err
		}
		c.problema(Problema{Tabela: nome, Texto: x.texto, Total: x.n, Rotulos: [2]string{x.rotulo, ""}, Exemplos: ex})
	}
	if n := resto[1] - resto[3]; e.LinhasSomem != "" && resto[5] == 0 {
		c.confere("%s: %s %s onde %s", nome, concorda(n, "sumiu", "sumiram"), Linhas(n), e.LinhasSomem)
	}
	if n := resto[2] - resto[4]; e.LinhasAparecem != "" && n > 0 {
		c.confere("%s: %s %s onde %s", nome, concorda(n, "surgiu", "surgiram"), Linhas(n), e.LinhasAparecem)
	}
	return nil
}

// mostrar tira os zeros que a conta da regra deixa à direita: 1999.00 vira 1999.
func mostrar(lado string, i int, v *verificacao) string {
	if v.regra != nil && slices.Contains(numericos, v.coluna.base) {
		return fmt.Sprintf("trim_scale(%s.v%d)::text", lado, i)
	}
	return fmt.Sprintf("%s.v%d::text", lado, i)
}

func texto(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (c *comparador) porConteudo(ctx context.Context, p *par) error {
	nome := p.antes.exibir()
	var a, d []string
	for i, par := range p.colunas {
		a = append(a, fmt.Sprintf("%s as c%d", forma(id(par[0].nome), par[0].base, par[1].base), i))
		d = append(d, fmt.Sprintf("%s as c%d", forma(id(par[1].nome), par[1].base, par[0].base), i))
	}
	total, err := c.contar(ctx, "select count(*) from "+p.depois.origem())
	if err != nil {
		return err
	}
	la := fmt.Sprintf("select %s from %s", strings.Join(a, ", "), p.antes.guardada())
	ld := fmt.Sprintf("select %s from %s", strings.Join(d, ", "), p.depois.origem())
	t := Tabela{Nome: nome, Antes: p.antes.linhas, Depois: total}
	for _, x := range []struct {
		n          *int64
		sql        string
		um, varios string
		rotulo     string
	}{
		{&t.Sumiram, la + " except all " + ld, "sumiu ", "sumiram ", "era"},
		{&t.Surgiram, ld + " except all " + la, "surgiu ", "surgiram ", "é"},
	} {
		if *x.n, err = c.contar(ctx, "select count(*) from ("+x.sql+") x"); err != nil {
			return err
		}
		if *x.n == 0 {
			continue
		}
		ex, err := c.exemplos(ctx, fmt.Sprintf("select '', (x.*)::text, '' from (%s) x order by 2 limit %d", x.sql, c.amostra))
		if err != nil {
			return err
		}
		c.problema(Problema{Tabela: nome, Texto: concorda(*x.n, x.um, x.varios) + Linhas(*x.n), Total: *x.n, Rotulos: [2]string{x.rotulo, ""}, Exemplos: ex})
	}
	c.laudo.Tabelas = append(c.laudo.Tabelas, t)
	return nil
}
