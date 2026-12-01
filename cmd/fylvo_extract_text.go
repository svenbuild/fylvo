package cmd

import (
	"os"

	"github.com/cloudreve/Cloudreve/v4/pkg/searcher/textextract"
	"github.com/spf13/cobra"
)

// Fylvo: the process in which the server takes the text out of one document, see textextract.
func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use:    textextract.Command,
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			os.Exit(textextract.Main(args[0], os.Stdin, os.Stdout))
		},
	})
}
