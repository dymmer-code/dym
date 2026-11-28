package cmd

import (
	"fmt"
	"strings"

	"github.com/dymmer-code/dym/internal/credentials"
	"github.com/dymmer-code/dym/internal/daemon"
	"github.com/dymmer-code/dym/internal/serviceregistration"
	"github.com/spf13/cobra"
)

// newServerRegisterCommand is `dym host mail register` and `dym host web register`: the owner of a paired host says, from
// the host, that it is a mail server or a web server. Dymmer creates the profile of the server (owned by the user, for
// this host) and gives its secret once, which is written where the plugin of that server reads it. It needs a token of
// the API with the scope `mail_server:register` or `web_server:register` and no restrictions: it is the consent of the
// owner, and it is used for this and not kept.
func newServerRegisterCommand(deps Dependencies, kind string) *cobra.Command {
	var flags daemonFlags
	var hostname, name, secretFile, caFile string
	group := &cobra.Command{Use: kind, Short: fmt.Sprintf("Register this host as a %s server", kind)}
	register := &cobra.Command{
		Use:   "register",
		Short: fmt.Sprintf("Register this paired host as your %s server in Dymmer", kind),
		Long: fmt.Sprintf("Register this paired host as your %s server. Dymmer creates its profile, owned by you, and gives its secret\n", kind) +
			"once; it is written to the file of the secrets of this host (mode 0600), where the plugin of that server reads it.\n" +
			"Run it again with the same options to check: it proves itself with the secret it has and changes nothing.\n\n" +
			fmt.Sprintf("It needs a token of the API with the scope %s_server:register and no restrictions (DYMMER_TOKEN or the one of\n", kind) +
			"`dym auth login`), and this host paired with `dym auth daemon`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			socket, statePath, err := flags.resolve(deps)
			if err != nil {
				return err
			}
			state, err := daemon.LoadState(statePath)
			if err != nil {
				return err
			}
			token, _, err := credentials.Resolve(deps.Env, deps.Store)
			if err != nil {
				return err
			}
			if hostname == "" && deps.Inventory != nil {
				hostname = deps.Inventory().Hostname
			}
			if secretFile == "" {
				secretFile = deps.pluginLocations().SecretFile(kind)
			}
			server := strings.TrimSuffix(socket, "/daemon/websocket")
			server = strings.Replace(server, "wss://", "https://", 1)
			server = strings.Replace(server, "ws://", "http://", 1)

			result, err := serviceregistration.Register(cmd.Context(), serviceregistration.Options{
				Kind: kind, Server: server, HostID: state.HostID, HostSecret: state.Secret, Token: token,
				Hostname: hostname, Name: name, SecretFile: secretFile, CAFile: caFile,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(deps.Out, "Registered %s as your %s server (%s). Its secret is in %s.\n", result.Hostname, kind, result.ServerID, secretFile)
			if !result.Working() {
				fmt.Fprintf(deps.Out, "\nIt is registered but it is waiting for a right: you have one %s server free and this is another, so it cannot sync with Dymmer until you get a right for it. Nothing else has to be done on this host.\n", kind)
			}
			return nil
		},
	}
	flags.addPairing(register)
	register.Flags().StringVar(&hostname, "hostname", "", "the name this server answers to, fully qualified (default: the hostname of this host)")
	register.Flags().StringVar(&name, "name", "", "a label for the server")
	register.Flags().StringVar(&secretFile, "secret-file", "", "where the secret is written (default: the secrets directory of dym, profile-secret-"+kind+")")
	register.Flags().StringVar(&caFile, "ca-file", "", "additional trusted CA certificate for a private Dymmer instance")
	group.AddCommand(register)
	return group
}
