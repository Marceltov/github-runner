// Command github-runner registers GitHub Actions self-hosted runners on this
// machine: Docker runners with their own Docker-in-Docker, and native macOS
// runners for Xcode jobs.
package main

import (
	"fmt"
	"os"
)

var version = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println("github-runner " + version)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: github-runner version")
	os.Exit(2)
}
