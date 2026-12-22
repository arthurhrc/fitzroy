// Antessala ensaia uma migração de PostgreSQL em uma cópia e mostra o que ela
// fez com os dados antes que ela chegue à produção.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/arthurhrc/antessala/internal/ensaio"
	"github.com/arthurhrc/antessala/internal/relato"
)

var errReprovou = errors.New("a migração foi reprovada")

func main() {
	err := rodar()
	if errors.Is(err, errReprovou) {
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "erro:", err)
		os.Exit(2)
	}
}

func rodar() error {
	amostra := flag.Int("amostra", 50, "linhas guardadas no relatório para cada problema")
	semValores := flag.Bool("sem-valores", false, "mostra só contagens e nomes, sem nenhum valor das linhas")
	saida := flag.String("relatorio", "antessala.html", "arquivo do relatório")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "uso: antessala [opções] ensaio.json")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 || *amostra < 1 {
		flag.Usage()
		return errors.New("informe um ensaio; a amostra começa em 1")
	}
	p, err := ensaio.Ler(flag.Arg(0))
	if err != nil {
		return err
	}
	// O Ctrl-C também precisa derrubar e apagar o servidor temporário.
	ctx, parar := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer parar()
	l, err := ensaio.Ensaiar(ctx, p, ensaio.Opcoes{Amostra: *amostra, SemValores: *semValores, Andamento: os.Stderr})
	if err != nil {
		return err
	}
	relato.Terminal(os.Stdout, l)
	if err := gravar(*saida, l); err != nil {
		return err
	}
	if len(l.Problemas) > 0 {
		return errReprovou
	}
	return nil
}

func gravar(caminho string, l *ensaio.Laudo) error {
	f, err := os.Create(caminho)
	if err != nil {
		return err
	}
	if err := errors.Join(relato.Escrever(f, l), f.Close()); err != nil {
		return err
	}
	if abs, err := filepath.Abs(caminho); err == nil {
		caminho = abs
	}
	fmt.Println("\nrelatório:", caminho)
	return nil
}
