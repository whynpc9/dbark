package profile

// DM8Driver pins the same archive in offline planning and the tagged driver.
var DM8Driver = Driver{
	Module: "gitee.com/chunanyong/dm", Version: "v1.8.23",
	SHA256: "2e394c2500561c1525bff6b0d7bfb23666cab08db831a82535d9589bd069c526",
	Sum:    "h1:IadSVTP3l1qv41yzTaHffpsAdNtyR3Bl2FwR9Xpgpb8=",
}

// One session is held by the controller throughout a migration.
const DM8Connections = 8
