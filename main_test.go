package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Do comando ao relatório, com o servidor temporário que o usuário teria.
func TestExemploIngenuoDePontaAPonta(t *testing.T) {
	pasta := t.TempDir()
	exe := filepath.Join(pasta, "antessala.exe")
	if s, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, s)
	}
	temp := filepath.Join(pasta, "temp")
	if err := os.Mkdir(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	html := filepath.Join(pasta, "r.html")
	cmd := exec.Command(exe, "-relatorio", html, filepath.Join("exemplos", "centavos", "ingenua.json"))
	cmd.Env = append(os.Environ(), "TMPDIR="+temp, "TEMP="+temp, "TMP="+temp)
	saida, err := cmd.CombinedOutput()
	var saiu *exec.ExitError
	if !errors.As(err, &saiu) || saiu.ExitCode() != 1 {
		t.Fatalf("quero código 1, veio %v\n%s", err, saida)
	}
	if !strings.Contains(string(saida), "id = 2: esperado 1999, obtido 1998") {
		t.Errorf("faltou a linha errada:\n%s", saida)
	}
	relatorio, err := os.ReadFile(html)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(relatorio), "id = 5") {
		t.Error("faltou a linha errada no HTML")
	}
	sobras, err := os.ReadDir(temp)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sobras {
		if strings.HasPrefix(s.Name(), "antessala-") {
			t.Errorf("a cópia dos dados ficou em %s", s.Name())
		}
	}
}
