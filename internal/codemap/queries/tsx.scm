(program
  [
    (function_declaration name: (_) @name body: (_) @body)
    (generator_function_declaration name: (_) @name body: (_) @body)
    (export_statement
      [
        (function_declaration name: (_) @name body: (_) @body)
        (generator_function_declaration name: (_) @name body: (_) @body)
      ])
  ] @def.func)

(program
  [
    (_
      (variable_declarator
        name: (identifier) @name
        value: [(arrow_function body: (_) @body) (function_expression body: (_) @body)]) @def.func)
    (export_statement
      (_
        (variable_declarator
          name: (identifier) @name
          value: [(arrow_function body: (_) @body) (function_expression body: (_) @body)]) @def.func))
  ])

(program
  [
    (class_declaration name: (_) @name body: (_) @body)
    (abstract_class_declaration name: (_) @name body: (_) @body)
    (interface_declaration name: (_) @name body: (_) @body)
    (enum_declaration name: (_) @name body: (_) @body)
    (type_alias_declaration name: (_) @name)
    (export_statement
      [
        (class_declaration name: (_) @name body: (_) @body)
        (abstract_class_declaration name: (_) @name body: (_) @body)
        (interface_declaration name: (_) @name body: (_) @body)
        (enum_declaration name: (_) @name body: (_) @body)
        (type_alias_declaration name: (_) @name)
      ])
  ] @def.type)

(program
  [
    (_
      name: (_)? @qualifier
      body: (class_body
        [
          (method_definition name: (_) @name body: (_) @body)
          (public_field_definition
            name: (_) @name
            value: [(arrow_function body: (_) @body) (function_expression body: (_) @body)])
        ] @def.method))
    (export_statement
      (_
        name: (_)? @qualifier
        body: (class_body
          [
            (method_definition name: (_) @name body: (_) @body)
            (public_field_definition
              name: (_) @name
              value: [(arrow_function body: (_) @body) (function_expression body: (_) @body)])
          ] @def.method)))
  ])

(program
  [
    (lexical_declaration kind: "const" (variable_declarator name: (identifier) @name) @def.const)
    (export_statement (lexical_declaration kind: "const" (variable_declarator name: (identifier) @name) @def.const))
  ])

(program
  [
    (lexical_declaration kind: "let" (variable_declarator name: (identifier) @name) @def.var)
    (variable_declaration (variable_declarator name: (identifier) @name) @def.var)
    (export_statement
      [
        (lexical_declaration kind: "let" (variable_declarator name: (identifier) @name) @def.var)
        (variable_declaration (variable_declarator name: (identifier) @name) @def.var)
      ])
  ])

(call_expression function: (identifier) @ref.call)

(call_expression
  function: (member_expression
    object: (_) @qualifier
    property: (property_identifier) @ref.call))

(new_expression constructor: (identifier) @ref.type)

(type_identifier) @ref.type

(import_statement source: (string (string_fragment) @import))

(jsx_opening_element name: (identifier) @ref.call)

(jsx_self_closing_element name: (identifier) @ref.call)

(comment) @comment

; @guard is the one statement of an if's block, the if having no else.
(if_statement
  !alternative
  consequence: [
    (statement_block
      .
      [(return_statement) (throw_statement) (continue_statement) (break_statement)] @guard
      .)
    [(return_statement) (throw_statement) (continue_statement) (break_statement)] @guard
  ])
