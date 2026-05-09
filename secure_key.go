package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/99designs/keyring"
)

const (
	secretServiceName = "sumi-plugin-chat"
	apiKeySecretName  = "api-key"
)

type SecretStore interface {
	Get() (string, error)
	Set(value string) error
	Delete() error
	Has() (bool, error)
}

type systemSecretStore struct {
	ring keyring.Keyring
	key  string
}

func newSystemSecretStore() (SecretStore, error) {
	ring, err := keyring.Open(keyring.Config{
		ServiceName: secretServiceName,
	})
	if err != nil {
		return nil, fmt.Errorf("open secure key store: %w", err)
	}

	return &systemSecretStore{
		ring: ring,
		key:  apiKeySecretName,
	}, nil
}

func (s *systemSecretStore) Get() (string, error) {
	item, err := s.ring.Get(s.key)
	if err != nil {
		if errors.Is(err, keyring.ErrKeyNotFound) {
			return "", nil
		}
		return "", err
	}

	return strings.TrimSpace(string(item.Data)), nil
}

func (s *systemSecretStore) Set(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("API key is required")
	}

	return s.ring.Set(keyring.Item{
		Key:  s.key,
		Data: []byte(trimmed),
	})
}

func (s *systemSecretStore) Delete() error {
	if err := s.ring.Remove(s.key); err != nil && !errors.Is(err, keyring.ErrKeyNotFound) {
		return err
	}

	return nil
}

func (s *systemSecretStore) Has() (bool, error) {
	item, err := s.ring.Get(s.key)
	if err != nil {
		if errors.Is(err, keyring.ErrKeyNotFound) {
			return false, nil
		}
		return false, err
	}

	return strings.TrimSpace(string(item.Data)) != "", nil
}
