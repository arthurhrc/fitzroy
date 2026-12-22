// Package roteiro separa um arquivo SQL em comandos, sem carregá-lo inteiro.
// Entende o que o pg_dump gera: corpos de função, COPY com dados e as marcas
// que ele deixa para o psql.
package roteiro

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

type Comando struct {
	Texto string
	Linha int
	// Dados é o conteúdo de um COPY ... FROM stdin. Precisa ser lido antes de
	// pedir o próximo comando; o que sobrar é descartado.
	Dados io.Reader
}

// Resumo cabe em uma linha.
func (c Comando) Resumo() string {
	s := strings.Join(strings.Fields(semComentario(c.Texto)), " ")
	if r := []rune(s); len(r) > 90 {
		s = string(r[:89]) + "…"
	}
	return s
}

// SemValores é um resumo que para antes do primeiro texto, número ou parêntese.
func (c Comando) SemValores() string {
	var s []string
	for _, p := range strings.Fields(semComentario(c.Texto)) {
		if len(s) == 3 || strings.ContainsAny(p, "'$(") || digito(p[0]) || p[0] == '-' {
			break
		}
		s = append(s, p)
	}
	return strings.Join(append(s, "…"), " ")
}

// Palavras devolve as primeiras palavras em maiúsculas, para reconhecer o comando.
func (c Comando) Palavras(n int) string {
	p := strings.Fields(strings.ToUpper(semComentario(c.Texto)))
	return strings.Join(p[:min(n, len(p))], " ")
}

func semComentario(s string) string {
	for {
		s = strings.TrimSpace(s)
		switch {
		case strings.HasPrefix(s, "--"):
			_, s, _ = strings.Cut(s, "\n")
		case strings.HasPrefix(s, "/*"):
			s = s[fimDoBloco(s):]
		default:
			return s
		}
	}
}

// Comentários de bloco podem ser aninhados no PostgreSQL.
func fimDoBloco(s string) int {
	nivel := 0
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			nivel++
			i++
		case "*/":
			nivel--
			i++
			if nivel == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

type Leitor struct {
	r     *bufio.Reader
	linha int
	dados *dadosDoCopy
}

func Novo(r io.Reader) *Leitor {
	l := &Leitor{r: bufio.NewReaderSize(r, 1<<16), linha: 1}
	if b, _ := l.r.Peek(3); bytes.Equal(b, []byte("\xef\xbb\xbf")) {
		_, _ = l.r.Discard(3)
	}
	return l
}

var (
	copia       = regexp.MustCompile(`(?is)^COPY\s.*\sFROM\s+STDIN\b`)
	corpoAtomic = regexp.MustCompile(`(?is)^CREATE\s+(OR\s+REPLACE\s+)?(FUNCTION|PROCEDURE)\b`)
)

func (l *Leitor) ler() (byte, error) {
	b, err := l.r.ReadByte()
	if b == '\n' {
		l.linha++
	}
	return b, err
}

func (l *Leitor) espiar() byte {
	b, err := l.r.Peek(1)
	if err != nil {
		return 0
	}
	return b[0]
}

func letra(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

func digito(b byte) bool { return b >= '0' && b <= '9' }

func fimDeLinha(b byte) bool { return b == '\n' }

// Proximo devolve io.EOF quando o arquivo acaba.
func (l *Leitor) Proximo() (Comando, error) {
	if l.dados != nil {
		if _, err := io.Copy(io.Discard, l.dados); err != nil {
			return Comando{}, err
		}
		l.dados = nil
	}
	var b strings.Builder
	inicio, parenteses, blocos := 0, 0, 0
	for {
		c, err := l.ler()
		if errors.Is(err, io.EOF) {
			if inicio == 0 {
				return Comando{}, io.EOF
			}
			return Comando{Texto: strings.TrimSpace(b.String()), Linha: inicio}, nil
		}
		if err != nil {
			return Comando{}, err
		}
		if inicio == 0 && c == '\\' {
			resto, err := l.r.ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return Comando{}, err
			}
			nome, _, _ := strings.Cut(strings.TrimSpace(resto), " ")
			// O pg_dump cerca o arquivo com estes dois; não mudam o conteúdo.
			if nome != "restrict" && nome != "unrestrict" {
				return Comando{}, fmt.Errorf("linha %d: o comando \\%s é do psql e não é suportado", l.linha, nome)
			}
			l.linha++
			continue
		}
		comenta := c == '-' && l.espiar() == '-' || c == '/' && l.espiar() == '*'
		if inicio == 0 && !comenta && c > ' ' && c != ';' {
			inicio = l.linha
			b.Reset()
		}
		b.WriteByte(c)
		switch {
		case comenta && c == '-':
			if err = l.ate(&b, fimDeLinha); errors.Is(err, io.EOF) {
				err = nil
			}
		case comenta:
			err = l.bloco(&b)
		case c == '\'' || c == '"':
			err = l.aspas(&b, c, false)
		case c == '$':
			err = l.cifrao(&b)
		case letra(c):
			palavra := []byte{c}
			for p := l.espiar(); letra(p) || digito(p) || p == '$'; p = l.espiar() {
				_, _ = l.ler()
				palavra = append(palavra, p)
				b.WriteByte(p)
			}
			nome := strings.ToUpper(string(palavra))
			switch {
			case nome == "E" && l.espiar() == '\'':
				_, _ = l.ler()
				b.WriteByte('\'')
				err = l.aspas(&b, '\'', true)
			case nome == "BEGIN" && corpoAtomic.MatchString(b.String()):
				blocos++
			case nome == "CASE" && blocos > 0:
				blocos++
			case nome == "END" && blocos > 0:
				blocos--
			}
		case c == '(':
			parenteses++
		case c == ')':
			parenteses--
		case c == ';' && inicio == 0:
			b.Reset()
		case c == ';' && parenteses <= 0 && blocos == 0:
			cmd := Comando{Texto: strings.TrimSpace(strings.TrimSuffix(b.String(), ";")), Linha: inicio}
			if copia.MatchString(cmd.Texto) {
				if err := l.ate(nil, fimDeLinha); err != nil {
					return Comando{}, err
				}
				l.dados = &dadosDoCopy{l: l}
				cmd.Dados = l.dados
			}
			return cmd, nil
		}
		if errors.Is(err, io.EOF) {
			return Comando{}, fmt.Errorf("linha %d: o arquivo acaba no meio de um texto ou comentário", max(inicio, 1))
		}
		if err != nil {
			return Comando{}, err
		}
	}
}

func (l *Leitor) ate(b *strings.Builder, fim func(byte) bool) error {
	for {
		c, err := l.ler()
		if err != nil {
			return err
		}
		if b != nil {
			b.WriteByte(c)
		}
		if fim(c) {
			return nil
		}
	}
}

func (l *Leitor) bloco(b *strings.Builder) error {
	c, _ := l.ler()
	b.WriteByte(c)
	for nivel := 1; nivel > 0; {
		c, err := l.ler()
		if err != nil {
			return err
		}
		b.WriteByte(c)
		p := l.espiar()
		if c == '/' && p == '*' || c == '*' && p == '/' {
			_, _ = l.ler()
			b.WriteByte(p)
			if c == '/' {
				nivel++
			} else {
				nivel--
			}
		}
	}
	return nil
}

func (l *Leitor) aspas(b *strings.Builder, aspa byte, escape bool) error {
	for {
		c, err := l.ler()
		if err != nil {
			return err
		}
		b.WriteByte(c)
		if escape && c == '\\' || c == aspa && l.espiar() == aspa {
			if c, err = l.ler(); err != nil {
				return err
			}
			b.WriteByte(c)
			continue
		}
		if c == aspa {
			return nil
		}
	}
}

// cifrao lê um texto entre marcas como $$ ou $corpo$. Um $1 é só um parâmetro.
func (l *Leitor) cifrao(b *strings.Builder) error {
	if digito(l.espiar()) {
		return nil
	}
	marca := []byte{'$'}
	for marca[len(marca)-1] != '$' || len(marca) == 1 {
		p := l.espiar()
		if !letra(p) && !digito(p) && p != '$' {
			return nil
		}
		_, _ = l.ler()
		b.WriteByte(p)
		marca = append(marca, p)
	}
	fim := make([]byte, 0, len(marca)+1)
	return l.ate(b, func(c byte) bool {
		if fim = append(fim, c); len(fim) > len(marca) {
			fim = append(fim[:0], fim[1:]...)
		}
		return bytes.Equal(fim, marca)
	})
}

// dadosDoCopy entrega as linhas até a marca \. que encerra o COPY.
type dadosDoCopy struct {
	l     *Leitor
	sobra []byte
	fim   bool
}

func (d *dadosDoCopy) Read(p []byte) (int, error) {
	for len(d.sobra) == 0 {
		if d.fim {
			return 0, io.EOF
		}
		linha, err := d.l.r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		d.l.linha++
		if bytes.Equal(bytes.TrimRight(linha, "\r\n"), []byte(`\.`)) {
			d.fim = true
			continue
		}
		if err != nil {
			return 0, errors.New("o arquivo acaba no meio dos dados de um COPY; o dump está incompleto")
		}
		d.sobra = linha
	}
	n := copy(p, d.sobra)
	d.sobra = d.sobra[n:]
	return n, nil
}
