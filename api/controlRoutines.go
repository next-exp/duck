package main

import (
	"context"
	"fmt"

	duck "github.com/jmbenlloch/next_duck/pkg"
)

func getServerState(ip string, name string, grpcPort int, errorChan chan error, rpcClient RPCClient) {
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()

	err := rpcClient.GetState(ctx, ip, grpcPort)
	if err != nil {
		message := fmt.Errorf("could not get server state %s: %w", name, err)
		errorChan <- message
		return
	}
	errorChan <- nil
}

func getLDCStates(ldcs []duck.LDCConfiguration, rpcClient RPCClient) bool {
	// returns true if success
	nLDCs := len(ldcs)
	errorChan := make(chan error, nLDCs)
	for i := 0; i < nLDCs; i++ {
		go getServerState(ldcs[i].IP, ldcs[i].Name, ldcs[i].GRPCPort, errorChan, rpcClient)
	}
	success := true
	for i := 0; i < nLDCs; i++ {
		err := <-errorChan
		if err != nil {
			logger.NonStoppingError(err.Error())
			success = false
		}
	}
	return success
}

func getGDCStates(gdcs []duck.GDCConfiguration, rpcClient RPCClient) bool {
	// returns true if success
	nGDCs := len(gdcs)
	errorChan := make(chan error, nGDCs)
	for i := 0; i < nGDCs; i++ {
		go getServerState(gdcs[i].IP, gdcs[i].Name, gdcs[i].GRPCPort, errorChan, rpcClient)
	}
	success := true
	for i := 0; i < nGDCs; i++ {
		err := <-errorChan
		if err != nil {
			logger.NonStoppingError(err.Error())
			success = false
		}
	}
	return success
}
