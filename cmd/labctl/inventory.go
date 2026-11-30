package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/Nigh/HomeLabDock/internal/inventory"
)

func offlineInventory(args []string) {
	fs := flag.NewFlagSet("inventory", flag.ExitOnError)
	root := fs.String("path", ".", "infrastructure repository path")
	asJSON := fs.Bool("json", false, "output JSON")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}
	view, err := inventory.ReadDirectory(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(view.Inventory)
		return
	}
	_, _ = os.Stdout.WriteString(formatInventory(view.Inventory))
}

func formatInventory(inv inventory.Inventory) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Declared inventory (schema %d)\n\nHosts: %d\n", inv.SchemaVersion, len(inv.Hosts))
	for _, host := range inv.Hosts {
		fmt.Fprintf(&out, "  %-20s %s", strconv.Quote(host.Name), host.ID)
		if host.Location != "" {
			fmt.Fprintf(&out, "  location=%s", strconv.Quote(host.Location))
		}
		out.WriteByte('\n')
	}
	fmt.Fprintf(&out, "\nServices: %d\n", len(inv.Services))
	for _, service := range inv.Services {
		location := service.HostID
		if service.External {
			location = "external"
		}
		fmt.Fprintf(&out, "  %-24s host=%-18s type=%s", strconv.Quote(service.Name), location, strconv.Quote(service.Type))
		if service.Runtime != "" {
			fmt.Fprintf(&out, " runtime=%s", strconv.Quote(service.Runtime))
		}
		if service.Purpose != "" {
			fmt.Fprintf(&out, " — %s", strconv.Quote(service.Purpose))
		}
		out.WriteByte('\n')
	}
	fmt.Fprintf(&out, "\nConnections: %d\n", len(inv.Connections))
	for _, connection := range inv.Connections {
		fmt.Fprintf(&out, "  %s -> %s  %s", strconv.Quote(inventoryName(connection.Source, inv)), strconv.Quote(inventoryName(connection.Destination, inv)), strconv.Quote(connection.Type))
		if connection.Protocol != "" {
			fmt.Fprintf(&out, " (%s)", strconv.Quote(connection.Protocol))
		}
		if connection.Description != "" {
			fmt.Fprintf(&out, " — %s", strconv.Quote(connection.Description))
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func inventoryName(id string, inv inventory.Inventory) string {
	for _, host := range inv.Hosts {
		if host.ID == id {
			return host.Name
		}
	}
	for _, service := range inv.Services {
		if service.ID == id {
			return service.Name
		}
	}
	return id
}
