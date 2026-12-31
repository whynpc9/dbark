// Package dm8 exposes the archive lock to offline planning. The live
// driver and disposable contract probes require the dm8 build tag.
package dm8

import "github.com/whynpc9/dbark/internal/profile"

var Driver = profile.Driver{
	Module: "gitee.com/chunanyong/dm", Version: "v1.8.23",
	SHA256: "2e394c2500561c1525bff6b0d7bfb23666cab08db831a82535d9589bd069c526",
	Sum:    "h1:IadSVTP3l1qv41yzTaHffpsAdNtyR3Bl2FwR9Xpgpb8=",
}
