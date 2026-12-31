//go:build oceanbase

package main

import "github.com/whynpc9/dbark/internal/target/sqlprobe"

func init() { targetDrivers = append(targetDrivers, sqlprobe.OceanBaseDriver) }
