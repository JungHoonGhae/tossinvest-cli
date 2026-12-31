import { collect } from '@/lib/telemetry';

export const POST = (request: Request) => collect(request, process.env);
