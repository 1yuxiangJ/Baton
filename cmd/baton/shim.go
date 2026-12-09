package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/1yuxiangJ/Baton/internal/shim"
)

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	dir := fs.String("dir", shim.DefaultDir(), "shim directory")
	toolsFlag := fs.String("tools", "", "comma-separated tools to shim (default: installed build tools)")
	fs.Parse(args)

	shell := "zsh"
	if fs.NArg() > 0 {
		shell = fs.Arg(0)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	var tools []string
	if *toolsFlag != "" {
		for _, t := range strings.Split(*toolsFlag, ",") {
			if t = strings.TrimSpace(t); t != "" {
				tools = append(tools, t)
			}
		}
	}
	if _, err := shim.Install(*dir, self, os.Getenv("PATH"), tools); err != nil {
		return err
	}
	snippet, err := shim.ShellSnippet(shell, *dir)
	if err != nil {
		return err
	}
	fmt.Print(snippet)
	return nil
}

func cmdShim(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: baton shim install | list | uninstall [--dir DIR]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("shim "+sub, flag.ExitOnError)
	dir := fs.String("dir", shim.DefaultDir(), "shim directory")
	toolsFlag := fs.String("tools", "", "comma-separated tools (install only)")
	fs.Parse(args[1:])

	self, err := os.Executable()
	if err != nil {
		return err
	}

	switch sub {
	case "install":
		var tools []string
		if *toolsFlag != "" {
			for _, t := range strings.Split(*toolsFlag, ",") {
				if t = strings.TrimSpace(t); t != "" {
					tools = append(tools, t)
				}
			}
		}
		entries, err := shim.Install(*dir, self, os.Getenv("PATH"), tools)
		if err != nil {
			return err
		}
		fmt.Printf("installed %d shims in %s:\n", len(entries), *dir)
		for _, e := range entries {
			fmt.Printf("  %-12s -> %s\n", e.Tool, e.Target)
		}
		fmt.Printf("\nadd to ~/.zshrc:\n  eval \"$(%s init zsh)\"\n", self)
		return nil

	case "list":
		entries, err := shim.List(*dir, self, os.Getenv("PATH"))
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			fmt.Printf("no shims in %s\n", *dir)
			return nil
		}
		for _, e := range entries {
			fmt.Printf("%-12s -> %s\n", e.Tool, e.Target)
		}
		return nil

	case "uninstall":
		if err := shim.Uninstall(*dir); err != nil {
			return err
		}
		fmt.Printf("removed shims from %s\n", *dir)
		return nil

	default:
		return errors.New("usage: baton shim install | list | uninstall [--dir DIR]")
	}
}
