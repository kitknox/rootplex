// Package wire defines identifiers shared by control clients and the server.
package wire

const (
	MinimumClientRevision = 31
	Revision              = 57
	Version               = "0.1.2"
	Control               = "rex.control.v1"
	TerminalStream        = "rex.data.terminal.v1"
	ByteStream            = "rex.data.bytes.v1"
	AccountPrefix         = "rex.as."
	GatewayHeader         = "Rootplex-Account-Gateway"
	APCPrefix             = "\x1b_rex1;"
	CreatorPrefix         = "com.superlogical."
	Terminal              = CreatorPrefix + "terminal"
	Files                 = CreatorPrefix + "fs"
	Tunnel                = CreatorPrefix + "tunnel"
	Onboarding            = CreatorPrefix + "onboarding"
)
