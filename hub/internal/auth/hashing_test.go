package auth

import (
	"strings"
	"testing"
	"time"
)

func TestOnlyAFewHashesAreComputedAtOnce(t *testing.T) {
	for range cap(hashing) {
		hashing <- struct{}{}
	}
	done := make(chan struct{})
	go func() {
		CheckNoPassword("x")
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("a hash was computed while every slot was taken")
	case <-time.After(200 * time.Millisecond):
	}
	<-hashing
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the hash did not go ahead once a slot was free")
	}
	for range cap(hashing) - 1 {
		<-hashing
	}
}

func TestCheapHashesInTestsStillCheck(t *testing.T) {
	saved := params
	t.Cleanup(func() { params = saved })
	UseCheapHashesInTests()
	hash, err := HashPassword("pw")
	if err != nil || !strings.HasPrefix(hash, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Fatalf("hash = %q, %v", hash, err)
	}
	if ok, err := CheckPassword(hash, "pw"); !ok || err != nil {
		t.Errorf("the right password: %v %v", ok, err)
	}
}
