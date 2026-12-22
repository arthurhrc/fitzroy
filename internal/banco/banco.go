// Package banco abre o lugar do ensaio: um PostgreSQL temporário que restaura
// um dump, ou um banco que já existe e foi marcado como descartável.
package banco

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	pg "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/arthurhrc/antessala/internal/roteiro"
)

// Marca é o comentário que o banco precisa ter para ser aceito. Fica fora do
// pg_dump comum, então a cópia de um banco nunca nasce marcada por acidente.
const Marca = "descartavel"

var versoes = map[int]pg.PostgresVersion{
	13: pg.V13, 14: pg.V14, 15: pg.V15, 16: pg.V16, 17: pg.V17, 18: pg.V18,
}

// EhURL separa um endereço de banco de um caminho de arquivo.
func EhURL(s string) bool {
	s = strings.ToLower(s)
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

var senhaEmURL = regexp.MustCompile(`(?i)(postgres(?:ql)?://[^:/@\s]*:)[^\s/]*@`)

// SemSenha tira do texto a senha deste endereço e a de qualquer outro que apareça.
func SemSenha(texto, endereco string) string {
	texto = senhaEmURL.ReplaceAllString(texto, "${1}***@")
	if c, err := pgconn.ParseConfig(endereco); err == nil && c.Password != "" {
		for _, s := range []string{c.Password, url.QueryEscape(c.Password), url.PathEscape(c.Password)} {
			texto = strings.ReplaceAll(texto, s, "***")
		}
	}
	return texto
}

// Porta devolve uma porta livre.
func Porta() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Temporario sobe um servidor vazio em uma porta livre. Parar apaga tudo.
func Temporario(versao int) (endereco string, parar func() error, err error) {
	v, ok := versoes[versao]
	if !ok {
		return "", nil, fmt.Errorf("PostgreSQL %d não é suportado; use de 13 a 18", versao)
	}
	porta, err := Porta()
	if err != nil {
		return "", nil, err
	}
	pasta, err := os.MkdirTemp("", "antessala-")
	if err != nil {
		return "", nil, err
	}
	apagar := func() error {
		var err error
		// No Windows os arquivos podem continuar presos por um instante.
		for range 20 {
			if err = os.RemoveAll(pasta); err == nil {
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
		return fmt.Errorf("a pasta temporária %s ficou para trás: %w", pasta, err)
	}
	senha := rand.Text()
	s := pg.NewDatabase(pg.DefaultConfig().Version(v).Port(uint32(porta)).RuntimePath(filepath.Join(pasta, "pg")).
		Password(senha).Encoding("UTF8").Locale("C").Logger(io.Discard).StartTimeout(time.Minute).
		StartParameters(map[string]string{"fsync": "off", "timezone": "UTC", "listen_addresses": "127.0.0.1"}))
	if err := s.Start(); err != nil {
		return "", nil, errors.Join(fmt.Errorf("o PostgreSQL temporário não subiu: %w", err), apagar())
	}
	endereco = fmt.Sprintf("postgres://postgres:%s@127.0.0.1:%d/postgres?sslmode=disable", senha, porta)
	return endereco, func() error { return errors.Join(s.Stop(), apagar()) }, nil
}

// ConferirDescartavel só lê. Recusa o banco que não tem a marca ou que está
// em uso por mais alguém.
func ConferirDescartavel(ctx context.Context, endereco string) error {
	cfg, err := pgconn.ParseConfig(endereco)
	if err != nil {
		return err
	}
	for _, f := range cfg.Fallbacks {
		if f.Host != cfg.Host || f.Port != cfg.Port {
			return errors.New("recusado: o endereço tem mais de um servidor, e não dá para saber em qual a migração cairia")
		}
	}
	c, err := pgx.Connect(ctx, endereco)
	if err != nil {
		return err
	}
	defer c.Close(context.WithoutCancel(ctx))
	var nome, marca string
	var outros int
	err = c.QueryRow(ctx, `select current_database(),
		coalesce((select shobj_description(oid, 'pg_database') from pg_database where datname = current_database()), ''),
		(select count(*) from pg_stat_activity where datname = current_database()
			and pid <> pg_backend_pid() and backend_type = 'client backend')`).Scan(&nome, &marca, &outros)
	if err != nil {
		return err
	}
	if strings.TrimSpace(marca) != Marca {
		return fmt.Errorf("recusado: o banco %q não está marcado como descartável. A migração roda de verdade nele.\n"+
			"Se ele pode ser perdido, marque antes: COMMENT ON DATABASE %s IS '%s'",
			nome, pgx.Identifier{nome}.Sanitize(), Marca)
	}
	if outros > 0 {
		return fmt.Errorf("recusado: há %d outra(s) conexão(ões) abertas no banco %q; um banco descartável não está em uso", outros, nome)
	}
	return nil
}

// Restaurar carrega um pg_dump. O formato texto não depende de nada; os outros
// passam pelo pg_restore. Devolve avisos do que foi ajustado.
func Restaurar(ctx context.Context, endereco, arquivo string) ([]string, error) {
	info, err := os.Stat(arquivo)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		f, err := os.Open(arquivo)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		inicio := make([]byte, 262)
		n, _ := io.ReadFull(f, inicio)
		inicio = inicio[:n]
		if bytes.HasPrefix(inicio, []byte{0x1f, 0x8b}) {
			return nil, errors.New("a cópia está em gzip; descompacte antes")
		}
		if !bytes.HasPrefix(inicio, []byte("PGDMP")) && !bytes.HasSuffix(inicio, []byte("ustar")) {
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			return carregar(ctx, endereco, f)
		}
	}
	exe, err := exec.LookPath("pg_restore")
	if err != nil {
		return nil, errors.New("esta cópia não está em texto e precisa do pg_restore no PATH; ou gere outra com pg_dump --format=plain")
	}
	var erros bytes.Buffer
	cmd := exec.CommandContext(ctx, exe, "--file=-", arquivo)
	cmd.Stderr = &erros
	saida, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	avisos, err := carregar(ctx, endereco, saida)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("pg_restore: %w: %s", err, strings.TrimSpace(erros.String()))
	}
	return avisos, nil
}

var (
	semPapel     = regexp.MustCompile(`role "(.+)" does not exist`)
	semParametro = regexp.MustCompile(`unrecognized configuration parameter "(.+)"`)
)

func carregar(ctx context.Context, endereco string, r io.Reader) (avisos []string, err error) {
	c, err := pgx.Connect(ctx, endereco)
	if err != nil {
		return nil, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	l := roteiro.Novo(r)
	for {
		cmd, err := l.Proximo()
		if errors.Is(err, io.EOF) {
			return avisos, nil
		}
		if err != nil {
			return nil, fmt.Errorf("cópia: %w", err)
		}
		for {
			err = Executar(ctx, c, cmd)
			var e *pgconn.PgError
			if !errors.As(err, &e) || e.Code != "42704" {
				break
			}
			// Donos e permissões citam papéis que só existem no servidor de origem.
			if m := semPapel.FindStringSubmatch(e.Message); m != nil {
				if _, err := c.Exec(ctx, "create role "+pgx.Identifier{m[1]}.Sanitize()); err != nil {
					return nil, err
				}
				avisos = append(avisos, fmt.Sprintf("o papel %q não existia e foi criado sem permissões", m[1]))
				continue
			}
			// Um pg_dump mais novo que o servidor ajusta parâmetros que ele não conhece.
			if m := semParametro.FindStringSubmatch(e.Message); m != nil && cmd.Palavras(1) == "SET" {
				avisos = append(avisos, fmt.Sprintf("o parâmetro %q não existe nesta versão e foi ignorado", m[1]))
				err = nil
			}
			break
		}
		if err != nil {
			return nil, fmt.Errorf("a cópia não restaurou, linha %d: %w", cmd.Linha, err)
		}
	}
}

// Executar roda um comando, com os dados quando for um COPY.
func Executar(ctx context.Context, c *pgx.Conn, cmd roteiro.Comando) error {
	if cmd.Dados != nil {
		_, err := c.PgConn().CopyFrom(ctx, cmd.Dados, cmd.Texto)
		return err
	}
	return c.PgConn().Exec(ctx, cmd.Texto).Close()
}
