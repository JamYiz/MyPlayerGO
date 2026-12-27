// gen makes ../table.json.gz of bangumi-data's newest version (go generate
// ./internal/bangumi), or of the data.json named.
package main

import (
	"io"
	"log"
	"net/http"
	"os"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
)

func main() {
	var raw []byte
	var err error
	if len(os.Args) > 1 {
		raw, err = os.ReadFile(os.Args[1])
	} else {
		var resp *http.Response
		if resp, err = http.Get("https://cdn.jsdelivr.net/npm/bangumi-data@0.3/dist/data.json"); err == nil {
			raw, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
	}
	if err != nil {
		log.Fatal(err)
	}
	b, err := bangumi.Reduce(raw)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("table.json.gz", b, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("%d bytes", len(b))
}
