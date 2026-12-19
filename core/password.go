package core

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The pages' password keeps the team's pages from whoever can reach them but is not the human,
// such as anyone else on the tailnet. There is one password and no user. It is kept here only as
// a salted hash, with a login key: a device that gives the password gets the key, keeps it, and
// gives it from then on, so it does not ask again. A new password makes a new key, so every device
// asks again. Until there is one, as on a new machine or once the menu bar reset it, whoever opens
// the pages first chooses it, from any device.

// pagesPasswordFile holds the password's hash and the login key, readable by this user only.
const pagesPasswordFile = "secrets/pages.password"

// pagesLock is the file's content.
type pagesLock struct {
	Salt string `json:"salt"` // base64
	Hash string `json:"hash"` // base64, PBKDF2-SHA256 of the password
	Iter int    `json:"iter"`
	Key  string `json:"key"` // hex, what a device that gave the password keeps
}

// pagesIter is PBKDF2's work for a new password: a tenth of a second or so here, so a guess costs
// as much.
const pagesIter = 600_000

// pagesWrong is how long a wrong password waits for its answer; guesses wait their turn, one at
// a time.
var pagesWrong = time.Second

var pagesGuess sync.Mutex

func readPagesLock(root string) (*pagesLock, error) {
	b, err := os.ReadFile(filepath.Join(root, pagesPasswordFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l pagesLock
	if err := json.Unmarshal(b, &l); err != nil || l.Key == "" || l.Hash == "" {
		return nil, fmt.Errorf("%s cannot be read: remove it, and set the password again", pagesPasswordFile)
	}
	return &l, nil
}

// PagesPasswordSet says whether the pages in the team folder root have a password; until they
// do, whoever opens them first chooses it. A password file that cannot be read is one: no one gets
// in until the menu bar resets it.
func PagesPasswordSet(root string) bool {
	l, err := readPagesLock(root)
	return l != nil || err != nil
}

// PagesKeyValid says whether key, which a device kept, is the login key of the pages in root.
func PagesKeyValid(root, key string) bool {
	l, err := readPagesLock(root)
	return err == nil && l != nil && key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(l.Key)) == 1
}

// FirstPagesPassword makes password the pages' password when they have none yet, and returns
// its login key; one chosen meanwhile, from another device, stays.
func FirstPagesPassword(root, password string) (string, error) {
	pagesGuess.Lock()
	defer pagesGuess.Unlock()
	if PagesPasswordSet(root) {
		return "", errors.New("the password was chosen meanwhile, on another device: type it")
	}
	return SetPagesPassword(root, password)
}

// PagesLogin is the login key for password, or an error when it is not the pages' password.
// Wrong ones wait (pagesWrong), one at a time.
func PagesLogin(root, password string) (string, error) {
	pagesGuess.Lock()
	defer pagesGuess.Unlock()
	l, err := readPagesLock(root)
	if err != nil {
		return "", err
	}
	if l == nil {
		return "", errors.New("the pages have no password yet: choose one")
	}
	salt, serr := base64.StdEncoding.DecodeString(l.Salt)
	want, herr := base64.StdEncoding.DecodeString(l.Hash)
	if serr != nil || herr != nil || l.Iter < 1 {
		return "", fmt.Errorf("%s cannot be read: remove it, and set the password again", pagesPasswordFile)
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, l.Iter, len(want))
	if err != nil || subtle.ConstantTimeCompare(got, want) != 1 {
		time.Sleep(pagesWrong)
		return "", errors.New("that is not the password")
	}
	return l.Key, nil
}

// SetPagesPassword makes password the pages' password, with a new login key, which it returns:
// every device asks for the password again. "" resets it: whoever opens the pages next chooses
// the new one.
func SetPagesPassword(root, password string) (string, error) {
	path := filepath.Join(root, pagesPasswordFile)
	if password == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return "", nil
	}
	if len(password) > 1000 {
		return "", errors.New("that password is too long: keep it under 1000 characters")
	}
	salt, key := make([]byte, 16), make([]byte, 32)
	rand.Read(salt)
	rand.Read(key)
	hash, err := pbkdf2.Key(sha256.New, password, salt, pagesIter, 32)
	if err != nil {
		return "", err
	}
	l := pagesLock{Salt: base64.StdEncoding.EncodeToString(salt), Hash: base64.StdEncoding.EncodeToString(hash), Iter: pagesIter, Key: hex.EncodeToString(key)}
	b, _ := json.MarshalIndent(l, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pages.password.*.tmp") // CreateTemp makes it 0600
	if err != nil {
		return "", err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return l.Key, nil
}
