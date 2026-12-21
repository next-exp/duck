package main

import (
	"fmt"

	duck "github.com/jmbenlloch/next_duck/pkg"
	pb "github.com/jmbenlloch/next_duck/rpc/api"
)

func canonicalSipmReadout(in *pb.SipmReadout) (*pb.SipmReadout, error) {
	if in == nil {
		return nil, nil
	}
	masks, err := duck.CompileSipmReadout(in)
	if err != nil {
		return nil, err
	}
	out := &pb.SipmReadout{}
	for _, feb := range masks.Febs {
		out.Febs = append(out.Febs, &pb.SipmFeb{FebId: feb.FebId, ChannelMask: fmt.Sprintf("%016X", feb.ChannelMask)})
	}
	return out, nil
}
