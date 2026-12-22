// Package apoio sobe um PostgreSQL de verdade para os testes de um pacote.
package apoio

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/arthurhrc/antessala/internal/banco"
)

var servidor string
var criados int

func Rodar(m *testing.M) {
	endereco, parar, err := banco.Temporario(17)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	servidor = endereco
	codigo := m.Run()
	if err := parar(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		codigo = 1
	}
	os.Exit(codigo)
}

// Banco cria um banco só para este teste, com o conteúdo pedido.
func Banco(t *testing.T, marcado bool, sql string) string {
	t.Helper()
	nome := "t" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(t.Name()))
	criados++
	nome = fmt.Sprintf("%s_%d", nome[:min(len(nome), 50)], criados)
	SQL(t, servidor, "create database "+nome)
	if marcado {
		SQL(t, servidor, fmt.Sprintf("comment on database %s is '%s'", nome, banco.Marca))
	}
	u, err := url.Parse(servidor)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + nome
	t.Cleanup(func() { SQL(t, servidor, "drop database "+nome+" with (force)") })
	SQL(t, u.String(), sql)
	return u.String()
}

func SQL(t *testing.T, endereco, sql string) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, endereco)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if err := c.PgConn().Exec(ctx, sql).Close(); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

// Valor lê um único texto.
func Valor(t *testing.T, endereco, sql string) (s string) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, endereco)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if err := c.QueryRow(ctx, sql).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}
