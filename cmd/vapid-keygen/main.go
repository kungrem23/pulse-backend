// Generate persistent VAPID keys into a new, owner-readable file; never stdout.
package main

import (
	"fmt"
	webpush "github.com/SherClockHolmes/webpush-go"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: vapid-keygen OUTPUT_FILE")
		os.Exit(1)
	}
	priv, pub, e := webpush.GenerateVAPIDKeys()
	if e != nil {
		panic("key generation failed")
	}
	f, e := os.OpenFile(os.Args[1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		panic("cannot create new key file")
	}
	if _, e = fmt.Fprintf(f, "VAPID_PUBLIC_KEY=%s\nVAPID_PRIVATE_KEY=%s\n", pub, priv); e != nil {
		f.Close()
		panic("key file write failed")
	}
	if e = f.Close(); e != nil {
		panic("key file close failed")
	}
	fmt.Println("VAPID keys saved; keep the file private")
}
