// Package users is the in-memory user store from docs/auth.md (Quick start).
package users

import (
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/lynjsx/lyn-go/src/auth"
)

type Store struct {
	mu      sync.RWMutex
	byID    map[string]*auth.User
	byEmail map[string]*auth.User
	nextID  int
}

var Default = &Store{byID: map[string]*auth.User{}, byEmail: map[string]*auth.User{}}

var ErrEmailTaken = errors.New("that email is already registered")

func normalize(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func (s *Store) Create(email, name, password string) (*auth.User, error) {
	email = normalize(email)
	if email == "" || !strings.Contains(email, "@") {
		return nil, errors.New("enter a valid email address")
	}
	if len(password) < 8 {
		return nil, errors.New("the password must have at least 8 characters")
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.byEmail[email]; taken {
		return nil, ErrEmailTaken
	}
	s.nextID++
	u := &auth.User{ID: strconv.Itoa(s.nextID), Email: email, Name: strings.TrimSpace(name), Role: "member", PasswordHash: hash}
	s.byID[u.ID] = u
	s.byEmail[email] = u
	return u, nil
}

func (s *Store) FindByEmail(email string) (*auth.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byEmail[normalize(email)], nil
}

func (s *Store) FindByID(id string) (*auth.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byID[id], nil
}

func (s *Store) ListUsers() ([]*auth.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*auth.User, 0, len(s.byID))
	for _, u := range s.byID {
		out = append(out, u)
	}
	return out, nil
}
