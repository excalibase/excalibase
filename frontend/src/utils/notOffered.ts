// An install that does not mount a service answers its routes with 404. The
// project itself is known to exist by then, so the 404 means "not offered" and
// is not a failure to load. A single host with no function runtime says the same
// with a 503 and its own code (EXC-965).
interface RefusalShape {
  response?: { status?: number; data?: { code?: string } };
}

const FUNCTIONS_UNAVAILABLE = 'functions_unavailable';

export function isNotOffered(error: unknown): boolean {
  const response = (error as RefusalShape | null)?.response;
  return response?.status === 404 || (response?.status === 503 && response.data?.code === FUNCTIONS_UNAVAILABLE);
}
