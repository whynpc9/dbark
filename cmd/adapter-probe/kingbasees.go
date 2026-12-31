//go:build kingbasees

package main

import "github.com/whynpc9/dbark/internal/target/sqlprobe"

func init() { targets["kingbasees"] = sqlprobe.Kingbase }
