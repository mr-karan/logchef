/**
 * Log error messages in all environments
 * @param namespace Namespace/module for the error message
 * @param message Primary error message
 * @param args Additional arguments to log
 */
export function error(namespace: string, message: string, ...args: unknown[]): void {
  console.error(`[${namespace}]`, message, ...args);
}
