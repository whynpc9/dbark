//go:build kingbasees

package main

import "github.com/whynpc9/dbark/internal/target/sqlprobe"

func init() { targetDrivers = append(targetDrivers, sqlprobe.KingbaseDriver) }
