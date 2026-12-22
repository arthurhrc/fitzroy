// Package relato mostra o laudo no terminal e em um HTML só.
package relato

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"time"

	"github.com/arthurhrc/antessala/internal/ensaio"
)

//go:embed relato.html
var pagina string

var modelo = template.Must(template.New("relato").Funcs(template.FuncMap{
	"milhar": ensaio.Milhar,
	"linhas": ensaio.Linhas,
	"tempo":  ensaio.Tempo,
	"mais":   func(a, b int) int { return a + b },
	// Largura da barra em relação ao comando mais demorado.
	"parte": func(d time.Duration, passos []ensaio.Passo) int {
		var maior time.Duration
		for _, p := range passos {
			maior = max(maior, p.Duracao)
		}
		if maior == 0 {
			return 0
		}
		return int(100 * d / maior)
	},
}).Parse(pagina))

func Escrever(w io.Writer, l *ensaio.Laudo) error { return modelo.Execute(w, l) }

const poucos = 5

// Terminal escreve o resumo. A lista completa fica no HTML.
func Terminal(w io.Writer, l *ensaio.Laudo) {
	fmt.Fprintf(w, "%s\n%s sobre %s, PostgreSQL %s, em %s\n", l.Nome, l.Migracao, l.Copia, l.Versao, ensaio.Tempo(l.Duracao))
	if len(l.Problemas) == 0 {
		fmt.Fprintln(w, "\naprovada: nada fora do declarado")
	}
	for i, p := range l.Problemas {
		fmt.Fprintf(w, "\nreprova %d\n  ", i+1)
		if p.Tabela != "" {
			fmt.Fprint(w, p.Tabela, ": ")
		}
		fmt.Fprintln(w, p.Texto)
		vistos := p.Exemplos[:min(poucos, len(p.Exemplos))]
		for _, e := range vistos {
			fmt.Fprint(w, "    ")
			if e.Chave != "" {
				fmt.Fprint(w, e.Chave, ": ")
			}
			fmt.Fprint(w, p.Rotulos[0], " ", e.De)
			if p.Rotulos[1] != "" {
				fmt.Fprint(w, ", ", p.Rotulos[1], " ", e.Para)
			}
			fmt.Fprintln(w)
		}
		if n := p.Restam(len(vistos)); n > 0 && len(vistos) > 0 {
			fmt.Fprintf(w, "    e mais %s\n", ensaio.Milhar(n))
		}
	}
	lista(w, "confere", l.Conferidas)
	var travas []string
	for _, t := range l.Travas {
		if b := t.Bloqueia(); b != "" {
			travas = append(travas, fmt.Sprintf("%s: %s por %s (%s)", t.Tabela, b, ensaio.Tempo(t.Duracao), t.Onde))
		}
	}
	lista(w, "travas que bloqueiam", travas)
	lista(w, "notas", l.Notas)
}

func lista(w io.Writer, titulo string, itens []string) {
	if len(itens) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", titulo)
	for _, s := range itens {
		fmt.Fprintf(w, "  %s\n", s)
	}
}
