package hosting

import (
	"errors"
	"fmt"
	"sync"

	"github.com/egoist/mygo"
)

var ErrSecretNotFound = errors.New("secret not found")

type Secrets interface {
	Get(key string) (string, error)
	Set(key, value string) error
	Delete(key string) error
}

const (
	FieldAPIKey         = "api-key"
	FieldSFTPPassword   = "sftp-password"
	FieldSFTPPassphrase = "sftp-passphrase"
)

func SecretKey(targetID, field string) string {
	return fmt.Sprintf("sb.target.%s.%s", targetID, field)
}

type MemorySecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func NewMemorySecrets() *MemorySecrets {
	return &MemorySecrets{m: map[string]string{}}
}

func (m *MemorySecrets) Get(key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.m[key]
	if !ok {
		return "", ErrSecretNotFound
	}
	return v, nil
}

func (m *MemorySecrets) Set(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[key] = value
	return nil
}

func (m *MemorySecrets) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.m, key)
	return nil
}

type MyGoSecrets struct{}

func (MyGoSecrets) Get(key string) (string, error) {
	b, err := mygo.Secrets.Get(key)
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return "", ErrSecretNotFound
	}
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (MyGoSecrets) Set(key, value string) error {
	return mygo.Secrets.Set(key, []byte(value))
}

func (MyGoSecrets) Delete(key string) error {
	return mygo.Secrets.Delete(key)
}
