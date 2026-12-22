// Package ensaio roda uma migração em uma cópia e compara o antes com o depois.
package ensaio

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/arthurhrc/antessala/internal/banco"
)

// Plano é o arquivo que descreve o ensaio. Os caminhos são relativos a ele.
type Plano struct {
	Nome string `json:"nome"`
	// Copia é um arquivo do pg_dump, o endereço de um banco descartável ou
	// $VARIAVEL, para o endereço não ficar escrito no arquivo.
	Copia       string   `json:"copia"`
	Migracao    string   `json:"migracao"`
	Comando     []string `json:"comando"`
	Variaveis   []string `json:"variaveis"`
	Postgres    int      `json:"postgres"`
	TravaMaxima string   `json:"trava_maxima"`
	// TransacaoUnica roda o arquivo inteiro em uma transação, como fazem o
	// Prisma e outras ferramentas. As travas então só saem no fim.
	TransacaoUnica bool              `json:"transacao_unica"`
	Espera         map[string]Espera `json:"espera"`

	pasta  string
	limite time.Duration
}

// Espera declara o que a migração pode fazer em uma tabela.
type Espera struct {
	Mudam          []string `json:"mudam"`
	ColunasSomem   []string `json:"colunas_somem"`
	LinhasSomem    string   `json:"linhas_somem"`
	LinhasAparecem string   `json:"linhas_aparecem"`
	TabelaSome     bool     `json:"tabela_some"`
}

// regra é "coluna = expressão". A coluna é a de depois; a expressão só
// enxerga a linha de antes.
type regra struct{ coluna, expressao string }

var formaDaRegra = regexp.MustCompile(`(?s)^\s*("(?:[^"]|"")+"|[\pL_][\pL\d_$]*)\s*=\s*(\S.*)$`)

func lerRegra(s string) (regra, error) {
	m := formaDaRegra.FindStringSubmatch(s)
	if m == nil {
		return regra{}, fmt.Errorf("a regra %q precisa ter a forma \"coluna = expressão\"", s)
	}
	coluna := strings.ToLower(m[1])
	if m[1][0] == '"' {
		coluna = strings.ReplaceAll(m[1][1:len(m[1])-1], `""`, `"`)
	}
	return regra{coluna, strings.TrimSpace(m[2])}, nil
}

func Ler(caminho string) (*Plano, error) {
	f, err := os.Open(caminho)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	p := &Plano{}
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(p); err != nil {
		return nil, fmt.Errorf("%s: %w", caminho, err)
	}
	if p.pasta, err = filepath.Abs(filepath.Dir(caminho)); err != nil {
		return nil, err
	}
	if p.Nome == "" {
		p.Nome = filepath.Base(caminho)
	}
	return p, p.preparar()
}

func (p *Plano) preparar() error {
	if nome, ok := strings.CutPrefix(p.Copia, "$"); ok {
		if p.Copia = os.Getenv(nome); p.Copia == "" {
			return fmt.Errorf("a variável %s, com o endereço da cópia, está vazia", nome)
		}
	}
	if p.Copia == "" {
		return errors.New(`falta "copia"`)
	}
	if !banco.EhURL(p.Copia) {
		p.Copia = p.caminho(p.Copia)
	}
	if (p.Migracao == "") == (len(p.Comando) == 0) {
		return errors.New(`informe "migracao" ou "comando", um dos dois`)
	}
	if p.TransacaoUnica && p.Migracao == "" {
		return errors.New(`"transacao_unica" vale para "migracao"; com "comando", quem decide é a ferramenta`)
	}
	if p.Migracao != "" {
		p.Migracao = p.caminho(p.Migracao)
		if _, err := os.Stat(p.Migracao); err != nil {
			return err
		}
	}
	if p.Postgres == 0 {
		p.Postgres = 17
	}
	p.limite = time.Second
	if p.TravaMaxima != "" {
		d, err := time.ParseDuration(p.TravaMaxima)
		if err != nil || d <= 0 {
			return fmt.Errorf("trava_maxima %q não é uma duração, como 500ms ou 2s", p.TravaMaxima)
		}
		p.limite = d
	}
	for tabela, e := range p.Espera {
		vistas := map[string]bool{}
		for _, s := range e.Mudam {
			r, err := lerRegra(s)
			if err != nil {
				return fmt.Errorf("%s: %w", tabela, err)
			}
			if vistas[r.coluna] {
				return fmt.Errorf("%s: a coluna %s tem duas regras", tabela, r.coluna)
			}
			vistas[r.coluna] = true
		}
	}
	return nil
}

func (p *Plano) caminho(s string) string {
	if filepath.IsAbs(s) {
		return s
	}
	return filepath.Join(p.pasta, s)
}
