package misplaced

const StrayAction Action = "app:Stray"

const PairA, PairB Action = "app:A", "app:B"

const Converted = Action("app:Converted")

const (
	Block Action = "app:Block"
	BlockImplicit
)

const notAnAction = "plain"
