package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func main() {
	credentialKey := make([]byte, 32)
	if _, err := rand.Read(credentialKey); err != nil {
		fmt.Fprintln(os.Stderr, "Key generation failed.")
		os.Exit(1)
	}
	privateKey, publicKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		fmt.Fprintln(os.Stderr, "VAPID key generation failed.")
		os.Exit(1)
	}
	fmt.Printf("KERN_CREDENTIAL_KEY=%s\nKERN_VAPID_PUBLIC_KEY=%s\nKERN_VAPID_PRIVATE_KEY=%s\n",
		base64.RawStdEncoding.EncodeToString(credentialKey), publicKey, privateKey)
}
