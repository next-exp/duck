package main

import (
	"fmt"

	duck "github.com/jmbenlloch/next_duck/pkg"
)

func getProcessStates(s *DuckAPIServer) {
	configuration, err := duck.ReadConfigurationFromDB(s.queries)
	if err != nil {
		message := fmt.Errorf("could not read configuration from database: %w", err)
		logger.Slog.Error(message.Error())
		return
	}
	enabledLDCs := duck.EnabledLDCs(configuration.LDCs)
	enabledGDCs := duck.EnabledGDCs(configuration.GDCs)
	getLDCStates(enabledLDCs, s.rpcClient)
	getGDCStates(enabledGDCs, s.rpcClient)
}
