package ensaio

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Laudo é tudo o que o ensaio descobriu. Só os problemas reprovam.
type Laudo struct {
	Nome       string
	Copia      string
	Migracao   string
	Versao     string
	Duracao    time.Duration
	Limite     time.Duration
	Passos     []Passo
	Travas     []Trava
	Tabelas    []Tabela
	Problemas  []Problema
	Conferidas []string
	Notas      []string
	// Parou diz que a migração não chegou ao fim, e o diff não foi feito.
	Parou bool
}

type Passo struct {
	Linha   int
	Resumo  string
	Duracao time.Duration
}

type Tabela struct {
	Nome                       string
	Antes, Depois              int64
	Mudaram, Sumiram, Surgiram int64
	Sumiu                      bool
}

type Problema struct {
	Tabela   string
	Texto    string
	Total    int64
	Rotulos  [2]string
	Exemplos []Exemplo
}

type Exemplo struct{ Chave, De, Para string }

// Restam diz quantos casos ficaram de fora dos exemplos.
func (p Problema) Restam(mostrados int) int64 { return max(0, p.Total-int64(mostrados)) }

type Trava struct {
	Tabela  string
	Modo    string
	Duracao time.Duration
	Onde    string
}

// coberta diz que outra trava, pedida pelo mesmo comando na mesma tabela, já
// impedia tudo o que esta impede, por pelo menos o mesmo tempo.
func (l *Laudo) coberta(t Trava) bool {
	for _, o := range l.Travas {
		if o.Modo != t.Modo && o.Modo == "AccessExclusiveLock" && o.Tabela == t.Tabela && o.Onde == t.Onde && o.Duracao >= t.Duracao {
			return true
		}
	}
	return false
}

// Bloqueantes são as travas que pesam na decisão, sem repetição.
func (l *Laudo) Bloqueantes() (ts []Trava) {
	for _, t := range l.Travas {
		if t.Bloqueia() != "" && !l.coberta(t) {
			ts = append(ts, t)
		}
	}
	return
}

var bloqueios = map[string]string{
	"AccessExclusiveLock":   "leitura e escrita",
	"ExclusiveLock":         "escrita",
	"ShareRowExclusiveLock": "escrita",
	"ShareLock":             "escrita",
}

// Bloqueia diz o que a aplicação não consegue fazer enquanto a trava existe.
func (t Trava) Bloqueia() string { return bloqueios[t.Modo] }

func Milhar(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}

func plural(n int64, um, varios string) string {
	if n == 1 {
		return "1 " + um
	}
	return Milhar(n) + " " + varios
}

func concorda(n int64, um, varios string) string {
	if n == 1 {
		return um
	}
	return varios
}

func Linhas(n int64) string { return plural(n, "linha", "linhas") }

func Tempo(d time.Duration) string {
	if d < time.Millisecond {
		return "menos de 1 ms"
	}
	if d < time.Second {
		return fmt.Sprintf("%d ms", d.Milliseconds())
	}
	if d < time.Minute {
		return strings.Replace(fmt.Sprintf("%.1f s", d.Seconds()), ".", ",", 1)
	}
	return d.Round(time.Second).String()
}
