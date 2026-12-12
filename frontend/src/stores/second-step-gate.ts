import { create } from 'zustand';

// Platform staff without two-step sign-in are held at its set-up (EXC-990). The server says so on
// GET /auth/me and in every refusal; Studio then shows only the set-up page until it is on.
export const SECOND_STEP_ENROLMENT_REQUIRED = 'mfa_enrollment_required';

interface SecondStepGate {
  required: boolean;
  setRequired: (required: boolean) => void;
}

export const useSecondStepGate = create<SecondStepGate>((set) => ({
  required: false,
  setRequired: (required) => set({ required }),
}));
