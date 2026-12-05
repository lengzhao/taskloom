package lark

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"testing"
	"time"
)

func sign(ts, nonce, key string, body []byte) string {
	sum := sha256.Sum256([]byte(ts + nonce + key + string(body)))
	return hex.EncodeToString(sum[:])
}

func encrypt(t *testing.T, key string, plain []byte) string {
	t.Helper()
	k := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	data := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	return base64.StdEncoding.EncodeToString(append(iv, out...))
}

func TestVerifyAndDecrypt(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ts := strconv.FormatInt(now.Unix(), 10)
	body := []byte(`{"encrypt":"abc"}`)
	sig := sign(ts, "n1", "k", body)
	if err := verify(ts, "n1", "k", body, sig, now); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	tampered := append([]byte{}, body...)
	tampered[2] ^= 1
	if verify(ts, "n1", "k", tampered, sig, now) == nil {
		t.Fatal("tampered body accepted")
	}
	if verify(ts, "n1", "k", body, sig[:len(sig)-1]+"0x", now) == nil {
		t.Fatal("bad signature accepted")
	}
	old := strconv.FormatInt(now.Add(-6*time.Minute).Unix(), 10)
	if verify(old, "n1", "k", body, sign(old, "n1", "k", body), now) == nil {
		t.Fatal("stale timestamp accepted")
	}
	future := strconv.FormatInt(now.Add(6*time.Minute).Unix(), 10)
	if verify(future, "n1", "k", body, sign(future, "n1", "k", body), now) == nil {
		t.Fatal("future timestamp accepted")
	}
	if verify("abc", "n1", "k", body, sign("abc", "n1", "k", body), now) == nil {
		t.Fatal("unparsable timestamp accepted")
	}

	plain := []byte(`{"hello":"世界"}`)
	got, err := decrypt("k", encrypt(t, "k", plain))
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("decrypt = %q, %v", got, err)
	}
	for _, bad := range []string{"", "!!!", base64.StdEncoding.EncodeToString([]byte("short")), base64.StdEncoding.EncodeToString(make([]byte, 40))} {
		if _, err := decrypt("k", bad); err == nil {
			t.Fatalf("decrypt(%q) should fail", bad)
		}
	}
	if _, err := decrypt("other", encrypt(t, "k", plain)); err == nil {
		// wrong key almost always yields invalid padding; tolerate the 1/256 chance only by retrying
		if _, err := decrypt("other", encrypt(t, "k", plain)); err == nil {
			t.Fatal("wrong key decrypted twice")
		}
	}
}
