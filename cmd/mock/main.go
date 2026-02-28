// Simple HTTP backend used for testing.  Built-in `make backend-mock` target
// compiles and starts three copies on ports 8082/8083/8084.
package main

import (
	"fmt"
	"net/http"
	"os"
)

func main() {
	var port string
	if len(os.Args) == 2 {
		port = os.Args[1]
	} else {
		port = os.Getenv("PORT")
		if port == "" {
			fmt.Fprintf(os.Stderr, "usage: %s <port> (or set PORT env)\n", os.Args[0])
			os.Exit(1)
		}
	}

	http.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
	})
	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, port)
	})

	fmt.Printf("mock backend listening on %s\n", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		fmt.Fprintf(os.Stderr, "server error: %v\n", err)
		os.Exit(1)
	}
}
