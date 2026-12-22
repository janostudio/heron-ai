package workflow

// Pipeline applies stages in order.
type Pipeline struct {
	Stages []Stage
}

// Execute runs every stage in order and returns the final value.
func (p Pipeline) Execute(input string) string {
	value := input
	for _, stage := range p.Stages {
		value = stage.Run(value)
	}
	return value
}
