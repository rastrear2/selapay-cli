package events

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// CursorStore guarda a posição de leitura (spec 033, D3): com o cliente.
// O cursor é opaco: o SDK só lê e grava o texto, nunca o interpreta.
// Implemente para gravar onde quiser (o banco do seu sistema, por exemplo).
type CursorStore interface {
	// Load devolve o cursor salvo, ou "" na primeira vez.
	Load(ctx context.Context) (string, error)
	// Save grava o cursor; o agente chama só depois de tratar a página.
	Save(ctx context.Context, cursor string) error
}

// Locker é opcional num CursorStore: trava o cursor para um processo só
// (vários workers). Devolve quem solta. Sem ele, o agente avisa no log que
// deve rodar uma instância só por cursor.
type Locker interface {
	Lock(ctx context.Context) (unlock func(context.Context) error, err error)
}

// MemoryCursor guarda o cursor em memória: para teste e para quem não
// precisa da posição entre execuções (o selapay listen).
type MemoryCursor struct {
	mu    sync.Mutex
	value string
}

// NewMemoryCursor cria o cursor em memória com um valor inicial ("" é nenhum).
func NewMemoryCursor(initial string) *MemoryCursor { return &MemoryCursor{value: initial} }

// Load implementa CursorStore.
func (m *MemoryCursor) Load(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.value, nil
}

// Save implementa CursorStore.
func (m *MemoryCursor) Save(_ context.Context, cursor string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.value = cursor
	return nil
}

// Current é o valor atual.
func (m *MemoryCursor) Current() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.value
}

// FileCursor guarda o cursor num arquivo. Grava num temporário ao lado,
// com permissão 0600, e renomeia: quem cai no meio da gravação não deixa
// cursor pela metade.
type FileCursor struct{ path string }

// NewFileCursor cria o cursor no arquivo do caminho.
func NewFileCursor(path string) *FileCursor { return &FileCursor{path: path} }

// Load implementa CursorStore.
func (f *FileCursor) Load(context.Context) (string, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Save implementa CursorStore.
func (f *FileCursor) Save(_ context.Context, cursor string) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(f.path), filepath.Base(f.path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err = tmp.WriteString(cursor + "\n"); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}
