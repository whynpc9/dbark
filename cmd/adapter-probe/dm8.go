//go:build dm8

package main

import "github.com/whynpc9/dbark/internal/target/dm8"

func init() { targets["dm8"] = dm8.Run }
