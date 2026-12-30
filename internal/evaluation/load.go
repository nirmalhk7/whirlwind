package evaluation

import (
	"context"
	"encoding/json"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// Load reads durable evidence only. It never starts inference or runs checks.
func Load(ctx context.Context, s *store.Store) (Report, error) {
	records, err := loadEvaluationRecords(ctx, s)
	if err != nil {
		return Report{}, err
	}
	data, err := loadSampleData(records)
	if err != nil {
		return Report{}, err
	}
	tasks, known, err := evaluationTasks(records["execution_plans"])
	if err != nil {
		return Report{}, err
	}
	ids := make([]string, 0, len(tasks)+len(data.attempts))
	for id := range known {
		ids = append(ids, id)
	}
	for id := range data.attempts {
		if !known[id] {
			ids = append(ids, id)
		}
	}
	usage, err := s.TaskUsageReports(ctx, ids)
	if err != nil {
		return Report{}, err
	}
	return reportFromUsage(ctx, s, loadedEvaluation{tasks: tasks, known: known, data: data, usage: usage})
}

type loadedEvaluation struct {
	tasks []model.ExecutionPlan
	known map[string]bool
	data  sampleData
	usage map[string]*model.UsageReport
}

func reportFromUsage(ctx context.Context, s *store.Store, loaded loadedEvaluation) (Report, error) {
	samples, err := taskSamples(ctx, s, loaded.tasks, loaded.data, loaded.usage)
	if err != nil {
		return Report{}, err
	}
	operationSamples := unknownTaskSamples(loaded.data.attempts, loaded.known, loaded.data.categories, loaded.usage)
	samples = append(samples, operationSamples...)
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	return Build(samples), nil
}

func loadSampleData(records map[string][]model.Record) (sampleData, error) {
	byTask, err := attemptsByTask(records["sessions"])
	if err != nil {
		return sampleData{}, err
	}
	decisions, history, err := loadDecisions(records["outcomes"])
	if err != nil {
		return sampleData{}, err
	}
	categories, err := loadCategories(records["metrics"])
	if err != nil {
		return sampleData{}, err
	}
	interventions, err := countInterventions(records["audit"])
	if err != nil {
		return sampleData{}, err
	}
	return sampleData{attempts: byTask, categories: categories, decisions: decisions, history: history, interventions: interventions}, nil
}

func unknownTaskSamples(byTask map[string][]model.Attempt, known map[string]bool, categories map[string]string, reports map[string]*model.UsageReport) []Sample {
	samples := []Sample{}
	for id, attempts := range byTask {
		if known[id] {
			continue
		}
		usage := *reports[id]
		samples = append(samples, Sample{Operation: true, Task: model.ExecutionPlan{ID: id, Stage: "operation"}, Usage: usage, Entries: usage.Entries, Attempts: attempts, Category: categories[id]})
	}
	return samples
}

func loadEvaluationRecords(ctx context.Context, s *store.Store) (map[string][]model.Record, error) {
	records := make(map[string][]model.Record, 5)
	for _, kind := range []string{"execution_plans", "sessions", "outcomes", "metrics", "audit"} {
		items, err := s.List(ctx, kind)
		if err != nil {
			return nil, err
		}
		records[kind] = items
	}
	return records, nil
}

func loadDecisions(records []model.Record) (map[string]string, map[string][]string, error) {
	decisions, history := map[string]string{}, map[string][]string{}
	for _, record := range records {
		var outcome struct {
			Task     string `json:"plan_id"`
			Decision string `json:"human_decision"`
		}
		if err := json.Unmarshal(record.Data, &outcome); err != nil {
			return nil, nil, err
		}
		decisions[outcome.Task] = outcome.Decision
		history[outcome.Task] = append(history[outcome.Task], outcome.Decision)
	}
	return decisions, history, nil
}

func loadCategories(records []model.Record) (map[string]string, error) {
	categories := map[string]string{}
	for _, record := range records {
		var metric struct {
			Task     string `json:"plan_id"`
			Category string `json:"category"`
		}
		if err := json.Unmarshal(record.Data, &metric); err != nil {
			return nil, err
		}
		categories[metric.Task] = metric.Category
	}
	return categories, nil
}

func countInterventions(records []model.Record) (map[string]int, error) {
	interventions := map[string]int{}
	for _, record := range records {
		audit, err := store.Decode[model.Audit](record)
		if err != nil {
			return nil, err
		}
		if audit.Source == "local_operator" {
			interventions[audit.Task]++
		}
	}
	return interventions, nil
}

func attemptsByTask(records []model.Record) (map[string][]model.Attempt, error) {
	byTask := map[string][]model.Attempt{}
	for _, record := range records {
		attempt, err := store.Decode[model.Attempt](record)
		if err != nil {
			return nil, err
		}
		byTask[attempt.Task] = append(byTask[attempt.Task], attempt)
	}
	return byTask, nil
}

type sampleData struct {
	attempts      map[string][]model.Attempt
	categories    map[string]string
	decisions     map[string]string
	history       map[string][]string
	interventions map[string]int
}

func evaluationTasks(records []model.Record) ([]model.ExecutionPlan, map[string]bool, error) {
	tasks, known := make([]model.ExecutionPlan, 0, len(records)), map[string]bool{}
	for _, record := range records {
		task, err := store.Decode[model.ExecutionPlan](record)
		if err != nil {
			return nil, nil, err
		}
		known[task.ID] = true
		tasks = append(tasks, task)
	}
	return tasks, known, nil
}

func taskSamples(ctx context.Context, s *store.Store, tasks []model.ExecutionPlan, data sampleData, reports map[string]*model.UsageReport) ([]Sample, error) {
	samples := make([]Sample, 0, len(tasks))
	for _, task := range tasks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		usage := *reports[task.ID]
		isVerified := verified(ctx, s, task)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		samples = append(samples, Sample{Task: task, Usage: usage, Entries: usage.Entries, Attempts: data.attempts[task.ID], Category: data.categories[task.ID], Decision: data.decisions[task.ID], Decisions: data.history[task.ID], Verified: isVerified, Interventions: data.interventions[task.ID]})
	}
	return samples, nil
}
