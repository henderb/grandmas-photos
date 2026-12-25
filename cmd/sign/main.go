// Command sign makes the update key, and signs releases with it.
//
//	sign key                      make the key if there isn't one; print the public half
//	sign release VERSION FILE OUT write OUT, the signed update.json for FILE
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func keyPath() string {
	if p := os.Getenv("PHOTOS_UPDATE_KEY"); p != "" {
		return p
	}
	d, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	return filepath.Join(d, "grandmas-photos", "update.key")
}

func loadKey() ed25519.PrivateKey {
	raw, err := os.ReadFile(keyPath())
	if err != nil {
		log.Fatal(err)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		log.Fatal("the update key file is damaged")
	}
	return ed25519.NewKeyFromSeed(seed)
}

func main() {
	log.SetFlags(0)
	switch {
	case len(os.Args) == 2 && os.Args[1] == "key":
		if _, err := os.Stat(keyPath()); os.IsNotExist(err) {
			seed := make([]byte, ed25519.SeedSize)
			rand.Read(seed)
			if err := os.MkdirAll(filepath.Dir(keyPath()), 0o700); err != nil {
				log.Fatal(err)
			}
			if err := os.WriteFile(keyPath(), []byte(base64.StdEncoding.EncodeToString(seed)+"\n"), 0o600); err != nil {
				log.Fatal(err)
			}
			log.Printf("Made a new update key at %s. Keep a copy somewhere safe.", keyPath())
		}
		fmt.Println(base64.StdEncoding.EncodeToString(loadKey().Public().(ed25519.PublicKey)))
	case len(os.Args) == 5 && os.Args[1] == "release":
		version, err := strconv.Atoi(os.Args[2])
		if err != nil {
			log.Fatal(err)
		}
		data, err := os.ReadFile(os.Args[3])
		if err != nil {
			log.Fatal(err)
		}
		sum := sha256.Sum256(data)
		release, _ := json.Marshal(map[string]any{"version": version, "file": filepath.Base(os.Args[3]), "sha256": hex.EncodeToString(sum[:]), "size": len(data)})
		sig := ed25519.Sign(loadKey(), append([]byte("grandmas-photos-update-v1\n"), release...))
		out, _ := json.Marshal(map[string][]byte{"release": release, "signature": sig})
		if err := os.WriteFile(os.Args[4], out, 0o644); err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatal("usage: sign key | sign release VERSION FILE OUT")
	}
}
