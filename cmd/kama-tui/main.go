package main

import "fmt"

// Version matches src/kama_claude/__init__.py:1 (decision D10).
const Version = "0.0.1"

func main() {
	fmt.Println("kama-tui", Version)
}
