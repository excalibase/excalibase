import { api } from './client';

export interface HelpSource {
  title: string;
  url: string;
}

export interface HelpAnswer {
  answered: boolean;
  answer: string;
  sources: HelpSource[];
}

export const MAX_QUESTION_LENGTH = 1000;

export async function askHelp(question: string): Promise<HelpAnswer> {
  const { data } = await api.post<HelpAnswer>('/help/ask', { question });
  return data;
}
