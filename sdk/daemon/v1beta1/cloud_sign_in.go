package daemonv1beta1

// HeaderCloudSignIn names the sign-in at a Cloud that a call is for. The daemon answers the
// Cloud's own services on its socket, as whoever is signed in, and each answer has this
// header. A caller whose calls belong together repeats the first one it got. When another
// sign-in counts by then, the daemon refuses the call and sends nothing to the Cloud.
//
// CloudLinkService.WhoAmI takes and gives it too.
//
// A call that changes something is refused without it, so whoever wants a change has to
// read something first.
//
// The name is random. It tells nothing about the person and opens nothing.
const HeaderCloudSignIn = "Herdsman-Cloud-Sign-In"
