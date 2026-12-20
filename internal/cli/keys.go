package cli

import "github.com/kitknox/rootplex/internal/wire"

func keyEvent(input, action string) M { return wire.KeyEvent(input, action) }
