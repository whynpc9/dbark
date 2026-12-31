//go:build dm8

package main

import "github.com/whynpc9/dbark/internal/target/dm8"

func init() { targetDrivers = append(targetDrivers, dm8.Driver) }
