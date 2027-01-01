package profile

// The offline planner and tagged adapter use the same operator-supplied archive.
var KingbaseDriver = Driver{
	Module: "kingbase.com/gokb", Version: "v0.0.0-kes.9.4.19.4",
	SHA256: "4dc11d4a114737e83554acb8efba3cf71067d93aab0cd601693cb77e1a06eee6",
	Sum:    "h1:dnk5Blc98QxHRBz47PRbqeSTRnWja67Mk3Jddw/IJOg=",
}

// The controller holds one session for the lifetime of the run.
const KingbaseConnections = 5
