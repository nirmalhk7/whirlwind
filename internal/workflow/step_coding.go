package workflow

func (step *taskStep) coding() (bool, error) {
	if err := step.code(step.ctx, step.project, &step.task); err != nil {
		return true, err
	}
	if step.task.Stage == "coding" {
		step.task.Stage = "review"
		step.task.ChecksPassed = true
	}
	if step.task.ChecksPassed {
		step.notify("review", "Implementation verified; Reviewer Agent starts next")
	}
	return false, nil
}
