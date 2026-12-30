// Command mdsl validates embedded or local MDSL catalogs, explains model contracts,
// lists models/protocols, and optionally exports JSON IR.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/weifeng233/mdsl"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "check":
		os.Exit(runCheck(args))
	case "models":
		os.Exit(runModels(args))
	case "protocols":
		os.Exit(runProtocols(args))
	case "explain":
		os.Exit(runExplain(args))
	case "ir":
		os.Exit(runIR(args))
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "mdsl: unknown command %q\n", cmd)
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`mdsl — Model Service Description Language CLI (pure Go)

Usage:
  mdsl check [-dir DIR]            Parse and validate embedded (or DIR) catalog
  mdsl models [-dir DIR]           List all models
  mdsl protocols [-dir DIR]        List all wire protocols
  mdsl explain [-dir DIR] <model>  Print capability card for a model
  mdsl ir [-dir DIR] [-o FILE]     Export compiled IR JSON
`)
}

func loadCatalog(dir string) (*mdsl.Catalog, error) {
	if strings.TrimSpace(dir) != "" {
		return mdsl.LoadFS(os.DirFS(dir), ".")
	}
	return mdsl.LoadEmbedded()
}

func runCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	dir := fs.String("dir", "", "optional directory of .mdsl files (defaults to embedded catalog)")
	_ = fs.Parse(args)

	cat, err := loadCatalog(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check failed: %v\n", err)
		return 2
	}
	diags := cat.Validate()
	errCount := 0
	for _, d := range diags {
		mark := "·"
		if d.Severity == "error" {
			mark = "✗"
			errCount++
		} else if d.Severity == "warning" {
			mark = "!"
		}
		fmt.Printf("%s [%s] %s\n", mark, d.Code, d.Message)
	}
	fmt.Printf("OK: %d protocols, %d models, %d error(s)\n", len(cat.Protocols), len(cat.Models), errCount)
	if errCount > 0 {
		return 1
	}
	return 0
}

func runModels(args []string) int {
	fs := flag.NewFlagSet("models", flag.ExitOnError)
	dir := fs.String("dir", "", "optional directory of .mdsl files")
	_ = fs.Parse(args)

	cat, err := loadCatalog(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mdsl: %v\n", err)
		return 2
	}
	for _, id := range cat.ModelIDs() {
		fmt.Println(id)
	}
	return 0
}

func runProtocols(args []string) int {
	fs := flag.NewFlagSet("protocols", flag.ExitOnError)
	dir := fs.String("dir", "", "optional directory of .mdsl files")
	_ = fs.Parse(args)

	cat, err := loadCatalog(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mdsl: %v\n", err)
		return 2
	}
	for _, id := range cat.ProtocolIDs() {
		fmt.Println(id)
	}
	return 0
}

func runExplain(args []string) int {
	fs := flag.NewFlagSet("explain", flag.ExitOnError)
	dir := fs.String("dir", "", "optional directory of .mdsl files")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: mdsl explain [-dir DIR] <model>")
		return 2
	}
	cat, err := loadCatalog(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mdsl: %v\n", err)
		return 2
	}
	ref := fs.Arg(0)
	m := cat.FindModel(ref)
	if m == nil {
		fmt.Fprintf(os.Stderr, "model not found: %s\n", ref)
		return 2
	}
	prov, id, _ := strings.Cut(m.ID, "/")
	c := mdsl.ResolveContract(cat, mdsl.ModelMeta{Provider: prov, ID: id})
	fmt.Print(mdsl.Explain(c))
	return 0
}

func runIR(args []string) int {
	fs := flag.NewFlagSet("ir", flag.ExitOnError)
	dir := fs.String("dir", "", "optional directory of .mdsl files")
	outPath := fs.String("o", "", "output file (defaults to stdout)")
	_ = fs.Parse(args)

	cat, err := loadCatalog(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mdsl: %v\n", err)
		return 2
	}
	b, err := json.MarshalIndent(cat.ToIRDocument(), "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mdsl: %v\n", err)
		return 2
	}
	if *outPath != "" {
		if err := os.WriteFile(*outPath, b, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "mdsl: %v\n", err)
			return 2
		}
		fmt.Fprintf(os.Stderr, "IR written to %s (%d models, %d protocols)\n", *outPath, len(cat.Models), len(cat.Protocols))
		return 0
	}
	fmt.Println(string(b))
	return 0
}
