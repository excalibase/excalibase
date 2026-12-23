package model

import "testing"

func TestExecutionTerminalStates(t *testing.T) {
	want := map[ExecutionState]bool{
		ExecutionQueued: false, ExecutionRunning: false, ExecutionPaused: false, ExecutionKilling: false,
		ExecutionSuccess: true, ExecutionWarning: true, ExecutionFailed: true, ExecutionKilled: true,
	}
	for state, terminal := range want {
		if state.Terminal() != terminal {
			t.Errorf("%s terminal = %v, want %v", state, !terminal, terminal)
		}
	}
}

func TestTaskTerminalStates(t *testing.T) {
	want := map[TaskState]bool{
		TaskWaiting: false, TaskDormant: false, TaskQueued: false, TaskRunning: false, TaskPaused: false,
		TaskSuccess: true, TaskWarning: true, TaskFailed: true, TaskTimedOut: true, TaskKilled: true, TaskSkipped: true,
	}
	for state, terminal := range want {
		if state.Terminal() != terminal {
			t.Errorf("%s terminal = %v, want %v", state, !terminal, terminal)
		}
	}
}
