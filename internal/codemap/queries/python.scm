(module
  [
    (function_definition name: (identifier) @name body: (block) @body)
    (decorated_definition
      definition: (function_definition name: (identifier) @name body: (block) @body))
  ] @def.func)

(module
  [
    (class_definition name: (identifier) @name body: (block) @body)
    (decorated_definition
      definition: (class_definition name: (identifier) @name body: (block) @body))
  ] @def.type)

(module
  [
    (class_definition
      name: (identifier) @qualifier
      body: (block
        [
          (function_definition name: (identifier) @name body: (block) @body)
          (decorated_definition
            definition: (function_definition name: (identifier) @name body: (block) @body))
        ] @def.method))
    (decorated_definition
      definition: (class_definition
        name: (identifier) @qualifier
        body: (block
          [
            (function_definition name: (identifier) @name body: (block) @body)
            (decorated_definition
              definition: (function_definition name: (identifier) @name body: (block) @body))
          ] @def.method)))
  ])

(module
  (expression_statement
    (assignment left: (identifier) @name)) @def.var)

(call function: (identifier) @ref.call)

(call
  function: (attribute
    object: (_) @qualifier
    attribute: (identifier) @ref.call))

(import_from_statement module_name: (_) @import)

(import_statement name: (_) @import)

(comment) @comment

; An if with no else, folded when its block holds one jump (code.go).
(if_statement !alternative) @guard

; A string that may span lines, whose lines code keeps as they are.
(string) @string
