package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The pages' password is kept as a hash with a login key; the first password is chosen once, a new
// one makes a new key, and a file that cannot be read keeps everyone out until it is reset.
func TestThePagesPassword(t *testing.T) {
	root := t.TempDir()
	pagesWrong = 0
	if PagesPasswordSet(root) || PagesKeyValid(root, "") {
		t.Fatal("a new team has no password, and no key opens its pages")
	}
	key, err := FirstPagesPassword(root, "s3cret")
	if err != nil || key == "" || !PagesPasswordSet(root) || !PagesKeyValid(root, key) {
		t.Fatalf("the first chooses it: %q %v", key, err)
	}
	if fi, _ := os.Stat(filepath.Join(root, pagesPasswordFile)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("readable by this user only: %v", fi.Mode())
	}
	if _, err := FirstPagesPassword(root, "mine"); err == nil {
		t.Fatal("once chosen, it is not chosen again")
	}
	if got, err := PagesLogin(root, "s3cret"); got != key || err != nil {
		t.Fatalf("the password gives the key: %q %v", got, err)
	}
	if _, err := PagesLogin(root, "S3cret"); err == nil || PagesKeyValid(root, key[:10]) {
		t.Fatal("nothing else does")
	}
	again, _ := SetPagesPassword(root, "n3w")
	if again == key || PagesKeyValid(root, key) || !PagesKeyValid(root, again) {
		t.Fatal("a new password makes a new key, and the old one opens nothing")
	}
	os.WriteFile(filepath.Join(root, pagesPasswordFile), []byte("{"), 0o600)
	if _, err := PagesLogin(root, "n3w"); err == nil || !strings.Contains(err.Error(), "cannot be read") || !PagesPasswordSet(root) || PagesKeyValid(root, again) {
		t.Fatalf("a file that cannot be read keeps everyone out: %v", err)
	}
	if _, err := SetPagesPassword(root, ""); err != nil || PagesPasswordSet(root) {
		t.Fatalf("a reset leaves it to be chosen again: %v", err)
	}
}
