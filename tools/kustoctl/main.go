// Copyright 2026 Microsoft Corporation
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"

	"github.com/Azure/ARO-Tools/tools/kustoctl/cmd/entitygroups"
	"github.com/Azure/ARO-Tools/tools/kustoctl/cmd/scripts"
)

func main() {
	logger := logr.FromSlogHandler(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(logr.NewContext(context.Background(), logger), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := &cobra.Command{
		Use:           "kustoctl",
		Short:         "Kusto operations CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	entityGroupsCmd, err := entitygroups.NewEntityGroupsCommand()
	if err != nil {
		logger.Error(err, "failed to create entity-groups command")
		os.Exit(1)
	}
	cmd.AddCommand(entityGroupsCmd, scripts.NewScriptsCommand())

	if err := cmd.ExecuteContext(ctx); err != nil {
		logger.Error(err, "command failed")
		os.Exit(1)
	}
}
