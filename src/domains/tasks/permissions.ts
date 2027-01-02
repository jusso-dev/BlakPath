/** Capabilities that permit reading the board. */
export const TASK_READ = ['application:read-assigned', 'application:read-any'] as const;

/** Capabilities that permit changing the board. */
export const TASK_WRITE = ['application:read-any', 'application:assign'] as const;
