package daemon

// SetMainTip has r check main's tip (mainTipCheck), as it does by default,
// or with on false, on no pass, for the tests of other steps on a rig with
// Commands, whose passes main's check would otherwise take.
func (r *Runs) SetMainTip(on bool) { r.mainTipOff = !on }
