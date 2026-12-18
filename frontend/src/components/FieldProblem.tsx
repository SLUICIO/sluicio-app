// SPDX-License-Identifier: FSL-1.1-Apache-2.0

/**
 * What is wrong with one field, under that field. The input points at it
 * with aria-describedby and carries aria-invalid, which is also what
 * colours its border (styles.css). Keep it outside the <label>, or the
 * message becomes part of the field's name.
 */
export default function FieldProblem({ id, message }: { id: string; message?: string }) {
  if (!message) return null;
  return (
    <span id={id} className="form__problem">
      {message}
    </span>
  );
}
