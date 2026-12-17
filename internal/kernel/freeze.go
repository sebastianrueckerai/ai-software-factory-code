package kernel

// FreezeCardTitle is the stable title of a class's freeze card, true
// while the card is open and once it is done.
func FreezeCardTitle(class string) string {
	return "Model calls of the " + class + " class froze at the provider's limit"
}
