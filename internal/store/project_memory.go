package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"whirlwind/internal/model"
)

// ProjectRoleMemory is bounded independently of the generic resource history
// and its event stream. Replacing its lessons never copies notes to events.
type ProjectRoleMemory struct {
	Version       int
	PolicyHash    string
	PolicyVersion int
	Lessons       []model.RoleLesson
	Candidates    []model.RoleLessonCandidate
}

func (s *Store) ProjectRoleMemory(ctx context.Context, project, role string) (ProjectRoleMemory, error) {
	var memory ProjectRoleMemory
	var lessons, candidates []byte
	err := s.DB.QueryRowContext(ctx, `SELECT m.version,m.policy_hash,m.policy_version,m.lessons,COALESCE(c.candidates,'[]')
		FROM project_role_memory m LEFT JOIN project_role_memory_candidates c USING(project_id,role)
		WHERE m.project_id=? AND m.role=?`, project, role).
		Scan(&memory.Version, &memory.PolicyHash, &memory.PolicyVersion, &lessons, &candidates)
	if errors.Is(err, sql.ErrNoRows) {
		return memory, nil
	}
	if err != nil {
		return memory, err
	}
	if err := json.Unmarshal(lessons, &memory.Lessons); err != nil {
		return memory, err
	}
	return memory, json.Unmarshal(candidates, &memory.Candidates)
}

func (s *Store) SaveProjectRoleMemory(ctx context.Context, project, role string, memory ProjectRoleMemory, preconditions ...Change) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		if err := assertMemoryPreconditions(ctx, tx, preconditions); err != nil {
			return err
		}
		if err := writeProjectRoleMemory(ctx, tx, project, role, memory); err != nil {
			return err
		}
		return writeProjectRoleMemoryCandidates(ctx, tx, project, role, memory.Candidates)
	})
}

// ClearProjectRoleMemory clears manual and learned hints together. Historical
// reviews stay intact, but no longer seed a later Coder attempt.
func (s *Store) ClearProjectRoleMemory(ctx context.Context, project, role string, version int, preconditions ...Change) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		if err := assertMemoryPreconditions(ctx, tx, preconditions); err != nil {
			return err
		}
		if version != 0 {
			if err := writeProjectRoleMemory(ctx, tx, project, role, ProjectRoleMemory{Version: version, Lessons: []model.RoleLesson{}}); err != nil {
				return err
			}
			if err := writeProjectRoleMemoryCandidates(ctx, tx, project, role, nil); err != nil {
				return err
			}
		}
		if role == "code" {
			return deleteReviewRegressionLessons(ctx, tx, project)
		}
		return nil
	})
}

func deleteReviewRegressionLessons(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM resources WHERE kind='review_regression_lessons' AND id >= ? AND id < ?", project+":", project+";")
	return err
}

func writeProjectRoleMemoryCandidates(ctx context.Context, tx *sql.Tx, project, role string, candidates []model.RoleLessonCandidate) error {
	if len(candidates) == 0 {
		_, err := tx.ExecContext(ctx, "DELETE FROM project_role_memory_candidates WHERE project_id=? AND role=?", project, role)
		return err
	}
	raw, err := json.Marshal(candidates)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_role_memory_candidates VALUES(?,?,?)
		ON CONFLICT(project_id,role) DO UPDATE SET candidates=excluded.candidates`, project, role, string(raw))
	return err
}

func assertMemoryPreconditions(ctx context.Context, tx *sql.Tx, preconditions []Change) error {
	for _, check := range preconditions {
		if !check.isVersionPrecondition() {
			return ErrConflict
		}
		if err := assertResourceVersionTx(ctx, tx, check.Kind, check.ID, check.Expected); err != nil {
			return err
		}
	}
	return nil
}

func writeProjectRoleMemory(ctx context.Context, tx *sql.Tx, project, role string, memory ProjectRoleMemory) error {
	raw, err := json.Marshal(memory.Lessons)
	if err != nil {
		return err
	}
	lessons := string(raw)
	var result sql.Result
	if memory.Version == 0 {
		result, err = tx.ExecContext(ctx, "INSERT INTO project_role_memory VALUES(?,?,1,?,?,?) ON CONFLICT(project_id,role) DO NOTHING", project, role, memory.PolicyHash, memory.PolicyVersion, lessons)
	} else {
		result, err = tx.ExecContext(ctx, "UPDATE project_role_memory SET version=version+1,policy_hash=?,policy_version=?,lessons=? WHERE project_id=? AND role=? AND version=?",
			memory.PolicyHash, memory.PolicyVersion, lessons, project, role, memory.Version)
	}
	if err != nil {
		return err
	}
	return requireOneRow(result)
}

const reviewRegressionLessonLimit = 64

func pruneReviewRegressionLessons(ctx context.Context, tx *sql.Tx, id string) error {
	project, _, ok := strings.Cut(id, ":")
	if !ok || project == "" {
		return ErrConflict
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM resources WHERE kind='review_regression_lessons' AND id IN
		(SELECT id FROM resources WHERE kind='review_regression_lessons' AND id >= ? AND id < ?
		 ORDER BY updated_at DESC, id DESC LIMIT -1 OFFSET ?)`, project+":", project+";", reviewRegressionLessonLimit)
	return err
}

// ListReviewRegressionLessons bounds recall to this project's newest records.
func (s *Store) ListReviewRegressionLessons(ctx context.Context, project string) ([]model.Record, error) {
	return s.listRecords(ctx, `SELECT rowid,id,version,data,updated_at FROM resources
WHERE kind='review_regression_lessons' AND id >= ? AND id < ?
ORDER BY updated_at DESC,id DESC LIMIT ?`, project+":", project+";", reviewRegressionLessonLimit)
}
